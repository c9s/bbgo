"""Fubon sidecar: a local gRPC service that wraps the broker's Python SDK for the bbgo Fubon adapter.

Read-only for now: it reports the logged-in futures account and hands out the market data token.
See README.md for setup. The protocol is ../fubonpb/fubon.proto.
"""
import fcntl
import os
import signal
import socket
import stat
import sys
import threading
from concurrent import futures

import grpc

import fubon_pb2
import fubon_pb2_grpc

VERSION = "0.1.0"

# How long shutdown waits for an SDK call that is still in flight before giving up on a clean logout.
# fubon-neo 2.5.0 holds the GIL during a token exchange, so there shutdown cannot even start before
# the SDK gives up; this covers an SDK version that does not.
LOGOUT_WAIT_SECONDS = 5


class Sidecar(fubon_pb2_grpc.SidecarServicer):
    def __init__(self, sdk, account, sdk_version):
        self._sdk = sdk
        self._account = account
        self._sdk_version = sdk_version
        self._lock = threading.Lock()  # one SDK call at a time; the SDK does not document thread safety
        self._token = ""

    def Status(self, request, context):
        return fubon_pb2.StatusResponse(account=self._account, sidecar_version=VERSION, sdk_version=self._sdk_version)

    def GetMarketDataToken(self, request, context):
        token = self._token
        if token and not request.refresh:
            return fubon_pb2.GetMarketDataTokenResponse(token=token)
        # Never wait for the lock: waiters would use up the workers that Status needs. This does not
        # help while the SDK holds the GIL (fubon-neo 2.5.0 does, see README): then nothing answers.
        if not self._lock.acquire(blocking=False):
            context.abort(grpc.StatusCode.UNAVAILABLE, "another token exchange is in progress, retry")
        try:
            if self._token and not request.refresh:  # another request got one since the check above
                return fubon_pb2.GetMarketDataTokenResponse(token=self._token)
            token = ""
            try:
                token = self._sdk.exchange_realtime_token() or ""
            except Exception as e:  # the SDK raises its own types; any failure means no token
                print(f"token exchange failed: {e!r}", file=sys.stderr, flush=True)
            if not token:
                # keep the cached token: a concurrent refresh may already have replaced the rejected one
                context.abort(grpc.StatusCode.UNAVAILABLE, "market data token exchange failed, see the sidecar log")
            self._token = token
            return fubon_pb2.GetMarketDataTokenResponse(token=token)
        finally:
            self._lock.release()

    def logout(self):
        """Log the SDK out. Returns False, without logging out, if an SDK call is still in flight."""
        if not self._lock.acquire(timeout=LOGOUT_WAIT_SECONDS):
            return False
        try:
            self._sdk.logout()
        finally:
            self._lock.release()
        return True


def resolve_socket_path(socket_path):
    """Return the path with its directory resolved, so the directory checked is the one bound in.

    Not abspath: it drops "link/.." before resolving the link and so names a different directory.
    """
    name = os.path.basename(socket_path)
    if name in ("", ".", ".."):
        raise SystemExit(f"socket path {socket_path} must end in a file name")
    return os.path.join(os.path.realpath(os.path.dirname(socket_path) or "."), name)


def claim_socket_path(socket_path):
    """Refuse a socket path other users could reach, and take the path's lock so that two sidecars
    cannot serve on it. Returns the lock file; the claim lasts until it is closed.
    """
    socket_path = resolve_socket_path(socket_path)
    parent = os.path.dirname(socket_path)
    try:
        st = os.stat(parent)
    except FileNotFoundError:
        raise SystemExit(f"socket directory {parent} does not exist")
    if st.st_uid != os.getuid() or st.st_mode & 0o077:
        raise SystemExit(f"socket directory {parent} must be owned by you and closed to group and others (0700)")
    # gRPC unlinks an existing socket before binding, so whatever serves on it now would silently
    # lose its path. A lock held for the life of the process keeps out a second sidecar with no gap
    # between checking and binding; the probe below keeps out any other live service.
    # neither truncate nor follow a symlink: a link planted at this name must not redirect the write;
    # O_NONBLOCK makes a FIFO there fail instead of waiting for a reader
    try:
        fd = os.open(socket_path + ".lock", os.O_WRONLY | os.O_CREAT | os.O_NOFOLLOW | os.O_NONBLOCK, 0o600)
    except OSError as e:
        raise SystemExit(f"cannot open the lock file: {e}")
    lock = os.fdopen(fd, "w")
    try:
        try:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            raise SystemExit(f"another sidecar is already serving on {socket_path}")
        try:
            mode = os.lstat(socket_path).st_mode
        except FileNotFoundError:
            return lock
        if not stat.S_ISSOCK(mode):
            raise SystemExit(f"{socket_path} exists and is not a socket")
        with socket.socket(socket.AF_UNIX) as probe:
            try:
                probe.connect(socket_path)
            except (ConnectionRefusedError, FileNotFoundError):
                return lock  # left behind by a process that is gone; gRPC replaces it
            except OSError as e:  # e.g. a datagram socket, or one closed to us: it may well be in use
                raise SystemExit(f"cannot tell whether {socket_path} is in use: {e}")
        raise SystemExit(f"another process is already serving on {socket_path}")
    except BaseException:
        lock.close()
        raise


def pick_account(accounts, want):
    """Return the one futures account number to serve; accounts are the SDK's login result."""
    found = [a.account for a in accounts if a.account_type == "futopt" and (not want or a.account == want)]
    if len(found) != 1:
        raise SystemExit(f"expected exactly one futures account, found {len(found)}; set FUBON_ACCOUNT to choose")
    return found[0]


def serve(servicer, socket_path):
    """Start the service on a unix socket only the owner can open. The socket is the access boundary.

    Returns the server and the lock file that claims the path; close the lock after stopping the server.
    """
    socket_path = resolve_socket_path(socket_path)
    lock = claim_socket_path(socket_path)
    try:
        server = grpc.server(futures.ThreadPoolExecutor(max_workers=4))
        fubon_pb2_grpc.add_SidecarServicer_to_server(servicer, server)
        try:
            server.add_insecure_port("unix:" + socket_path)
        except RuntimeError as e:
            raise SystemExit(f"cannot listen on the socket, its path may be too long: {e}")
        os.chmod(socket_path, 0o600)  # its directory is already closed to others
        server.start()
    except BaseException:
        # ponytail: a bound but unstarted socket stays open (gRPC's stop() does not close it); main() exits next
        lock.close()
        raise
    return server, lock


def main():
    os.umask(0o077)  # the SDK writes logs into the working directory; keep everything owner-only
    env = os.environ
    try:
        user, password = env["FUBON_ID"], env["FUBON_PASSWORD"]
        cert_path, cert_password = env["FUBON_CERT_PATH"], env["FUBON_CERT_PASSWORD"]
        socket_path = env["FUBON_SIDECAR_SOCKET"]
    except KeyError as e:
        raise SystemExit(f"missing environment variable {e.args[0]}")

    import fubon_neo
    from fubon_neo.sdk import FubonSDK

    url = env.get("FUBON_URL")  # only for the broker's test environment
    try:
        sdk = FubonSDK(30, 2, url=url) if url else FubonSDK()
    except Exception as e:  # it connects here; the SDK does not document what it raises
        raise SystemExit(f"cannot connect to the broker: {e}")
    res = sdk.login(user, password, cert_path, cert_password)
    if not res.is_success:
        raise SystemExit(f"login failed: {res.message}")

    servicer = server = lock = None
    try:
        account = pick_account(res.data, env.get("FUBON_ACCOUNT"))
        servicer = Sidecar(sdk, account, fubon_neo.__version__)
        server, lock = serve(servicer, socket_path)
        signal.signal(signal.SIGTERM, lambda *_: server.stop(0))
        print(f"fubon sidecar {VERSION} serving on {socket_path}", flush=True)
        try:
            server.wait_for_termination()
        except KeyboardInterrupt:
            server.stop(0)
    finally:
        if server is not None:
            server.stop(0)  # no-op after a normal stop; otherwise nothing may answer once logged out
        if servicer is None:
            sdk.logout()
        elif not servicer.logout():
            # A worker is stuck inside the SDK; Python would wait for it forever at exit.
            print("an SDK call is still in flight, exiting without logout", file=sys.stderr, flush=True)
            os._exit(1)
        if lock is not None:
            lock.close()  # only after logout, so a new sidecar cannot start before this one is done


if __name__ == "__main__":
    main()
