"""Tests for the sidecar service with a fake SDK: no broker account or network needed. Run: python -m pytest"""
import fcntl
import os
import socket
import stat
import sys
import tempfile
import threading
from types import SimpleNamespace

import grpc
import pytest

import fubon_pb2
import fubon_pb2_grpc
import server

T = 5  # seconds; every RPC and wait has a deadline, so a regression fails instead of hanging


def assert_unlocked(path):
    """Fail if something in this process still holds the sidecar lock on path."""
    with open(path + ".lock") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)


class FakeSDK:
    def __init__(self):
        self.calls = 0
        self.fail = False
        self.empty = False
        # A threading.Event the call waits on. Unlike fubon-neo 2.5.0 the wait releases the GIL, so this
        # tests the locking only, not what a real stall looks like (see README).
        self.block = None
        self.started = threading.Event()
        self.logouts = 0

    def logout(self):
        self.logouts += 1

    def exchange_realtime_token(self):
        self.calls += 1
        self.started.set()
        if self.block:
            self.block.wait()
        if self.fail:
            raise RuntimeError("no session")
        if self.empty:
            return None
        return f"token-{self.calls}"


def token(stub, refresh=False):
    return stub.GetMarketDataToken(fubon_pb2.GetMarketDataTokenRequest(refresh=refresh), timeout=T).token


def status(stub):
    return stub.Status(fubon_pb2.StatusRequest(), timeout=T)


@pytest.fixture
def sidecar():
    sdk = FakeSDK()
    # not pytest's tmp_path: a unix socket path is limited to about 100 bytes
    with tempfile.TemporaryDirectory() as d:
        path = os.path.join(d, "s")
        srv, lock = server.serve(server.Sidecar(sdk, "1234567", "9.9.9"), path)
        with grpc.insecure_channel("unix:" + path) as channel:
            yield sdk, fubon_pb2_grpc.SidecarStub(channel), path
        if sdk.block:
            sdk.block.set()
        srv.stop(0)
        lock.close()


def test_socket_is_owner_only(sidecar):
    _, _, path = sidecar
    mode = os.stat(path).st_mode
    assert stat.S_ISSOCK(mode)
    assert stat.S_IMODE(mode) == 0o600


def test_status(sidecar):
    _, stub, _ = sidecar
    res = status(stub)
    assert (res.account, res.sidecar_version, res.sdk_version) == ("1234567", server.VERSION, "9.9.9")


def test_token_is_cached_until_refresh(sidecar):
    sdk, stub, _ = sidecar
    assert token(stub) == "token-1"
    assert token(stub) == "token-1"
    assert token(stub, refresh=True) == "token-2"
    assert sdk.calls == 2


def test_failed_refresh_is_reported_and_keeps_the_cached_token(sidecar):
    sdk, stub, _ = sidecar
    assert token(stub) == "token-1"

    sdk.fail = True
    with pytest.raises(grpc.RpcError) as e:
        token(stub, refresh=True)
    assert e.value.code() == grpc.StatusCode.UNAVAILABLE
    assert "no session" not in e.value.details()  # SDK error text stays in the sidecar log

    assert token(stub) == "token-1"  # another caller's token survives the failed refresh
    assert sdk.calls == 2

    sdk.fail = False
    assert token(stub, refresh=True) == "token-3"


def test_empty_token_is_a_failure(sidecar):
    sdk, stub, _ = sidecar
    sdk.empty = True
    with pytest.raises(grpc.RpcError) as e:
        token(stub)
    assert e.value.code() == grpc.StatusCode.UNAVAILABLE


def test_stalled_sdk_call_holds_one_worker_only(sidecar):
    sdk, stub, _ = sidecar
    assert token(stub) == "token-1"

    sdk.started.clear()
    sdk.block = threading.Event()
    stalled = stub.GetMarketDataToken.future(fubon_pb2.GetMarketDataTokenRequest(refresh=True), timeout=T)
    assert sdk.started.wait(T)  # the refresh now holds the lock inside the SDK
    for _ in range(8):  # more than the server has workers: none of these may wait
        with pytest.raises(grpc.RpcError) as e:
            token(stub, refresh=True)
        assert e.value.code() == grpc.StatusCode.UNAVAILABLE
    assert sdk.calls == 2
    assert token(stub) == "token-1"  # the cached token is still served
    assert status(stub).account == "1234567"

    sdk.block.set()
    assert stalled.result(timeout=T).token == "token-2"


def test_uncached_request_during_the_first_exchange_does_not_wait(sidecar):
    sdk, stub, _ = sidecar
    sdk.block = threading.Event()
    first = stub.GetMarketDataToken.future(fubon_pb2.GetMarketDataTokenRequest(), timeout=T)
    assert sdk.started.wait(T)
    with pytest.raises(grpc.RpcError) as e:
        token(stub)
    assert e.value.code() == grpc.StatusCode.UNAVAILABLE
    assert sdk.calls == 1

    sdk.block.set()
    assert first.result(timeout=T).token == "token-1"


def test_token_cached_while_waiting_for_the_lock_is_reused():
    sdk = FakeSDK()
    servicer = server.Sidecar(sdk, "1234567", "9.9.9")
    real = servicer._lock

    class LateLock:  # the first exchange finishes between this request's cache check and its lock
        def acquire(self, **kwargs):
            servicer._token = "token-from-the-first-request"
            return real.acquire(**kwargs)

        def release(self):
            real.release()

    servicer._lock = LateLock()
    res = servicer.GetMarketDataToken(fubon_pb2.GetMarketDataTokenRequest(), context=None)
    assert res.token == "token-from-the-first-request"
    assert sdk.calls == 0


def test_logout_waits_for_the_sdk_call_in_flight(monkeypatch):
    monkeypatch.setattr(server, "LOGOUT_WAIT_SECONDS", 0.1)
    sdk = FakeSDK()
    servicer = server.Sidecar(sdk, "1234567", "9.9.9")

    servicer._lock.acquire()  # as if a token exchange were stalled
    assert servicer.logout() is False
    assert sdk.logouts == 0

    servicer._lock.release()
    assert servicer.logout() is True
    assert sdk.logouts == 1


def test_second_sidecar_on_a_live_socket_is_refused(sidecar):
    _, stub, path = sidecar
    with pytest.raises(SystemExit, match="another sidecar is already serving"):
        server.serve(server.Sidecar(FakeSDK(), "7654321", "9.9.9"), path)
    assert status(stub).account == "1234567"


def test_another_live_service_on_the_path_is_refused():
    with tempfile.TemporaryDirectory() as d:
        path = os.path.join(d, "s")
        with socket.socket(socket.AF_UNIX) as other:
            other.bind(path)
            other.listen()
            inode = os.lstat(path).st_ino
            # keep the exception alive: freeing it would close a leaked lock and hide the leak
            with pytest.raises(SystemExit, match="another process is already serving") as refused:
                server.serve(server.Sidecar(FakeSDK(), "1", "1"), path)
            assert os.lstat(path).st_ino == inode  # the other service keeps its socket
            assert_unlocked(path)
            del refused


def test_a_socket_that_cannot_be_probed_is_left_alone():
    with tempfile.TemporaryDirectory() as d:
        path = os.path.join(d, "s")
        with socket.socket(socket.AF_UNIX, socket.SOCK_DGRAM) as other:  # in use, but refuses a stream connect
            other.bind(path)
            inode = os.lstat(path).st_ino
            with pytest.raises(SystemExit, match="cannot tell whether") as refused:
                server.serve(server.Sidecar(FakeSDK(), "1", "1"), path)
            assert os.lstat(path).st_ino == inode
            assert_unlocked(path)
            del refused


def test_socket_path_checks(monkeypatch):
    with tempfile.TemporaryDirectory() as d:
        with pytest.raises(SystemExit, match="does not exist"):
            server.claim_socket_path(os.path.join(d, "missing", "s"))

        for name in ("", ".", ".."):
            with pytest.raises(SystemExit, match="must end in a file name"):
                server.claim_socket_path(os.path.join(d, name))

        path = os.path.join(d, "s")
        server.claim_socket_path(path).close()  # nothing there yet

        open(path, "w").close()
        with pytest.raises(SystemExit, match="not a socket") as refused:
            server.claim_socket_path(path)
        assert_unlocked(path)
        del refused
        os.unlink(path)

        with socket.socket(socket.AF_UNIX) as real:
            real.bind(os.path.join(d, "real"))
            os.symlink("real", path)
            with pytest.raises(SystemExit, match="not a socket"):  # a link to a socket is not one
                server.claim_socket_path(path)
            os.unlink(path)

        for mode in (0o750, 0o705, 0o701):
            os.chmod(d, mode)
            with pytest.raises(SystemExit, match="closed to group and others"):
                server.claim_socket_path(path)
        os.chmod(d, 0o700)

        os.unlink(path + ".lock")
        with open(os.path.join(d, "victim"), "w") as victim:
            victim.write("keep me")
        os.symlink("victim", path + ".lock")
        with pytest.raises(SystemExit, match="cannot open the lock file"):  # refused, not followed
            server.claim_socket_path(path)
        with open(os.path.join(d, "victim")) as victim:
            assert victim.read() == "keep me"
        os.unlink(path + ".lock")

        os.mkfifo(path + ".lock")
        with pytest.raises(SystemExit, match="cannot open the lock file"):  # must not wait for a reader
            server.claim_socket_path(path)
        os.unlink(path + ".lock")

        monkeypatch.setattr(server.os, "getuid", lambda: os.stat(d).st_uid + 1)
        with pytest.raises(SystemExit, match="must be owned by you"):
            server.claim_socket_path(path)


def test_socket_directory_is_checked_after_resolving_links():
    with tempfile.TemporaryDirectory() as d:
        os.mkdir(os.path.join(d, "private"), 0o700)
        os.makedirs(os.path.join(d, "open", "sub"))
        os.chmod(os.path.join(d, "open"), 0o755)
        os.symlink(os.path.join(d, "open", "sub"), os.path.join(d, "private", "link"))
        server.claim_socket_path(os.path.join(d, "private", "s")).close()  # the private directory passes
        # "link/.." is d/open, not d/private: abspath would check the wrong directory
        with pytest.raises(SystemExit, match="closed to group and others"):
            server.claim_socket_path(os.path.join(d, "private", "link", "..", "s"))


def test_relative_socket_path(monkeypatch):
    with tempfile.TemporaryDirectory() as d:
        monkeypatch.chdir(d)
        srv, lock = server.serve(server.Sidecar(FakeSDK(), "1", "1"), "s")
        try:
            with grpc.insecure_channel("unix:" + os.path.join(d, "s")) as channel:
                assert status(fubon_pb2_grpc.SidecarStub(channel)).account == "1"
        finally:
            srv.stop(0)
            lock.close()


def test_overlong_socket_path_is_refused():
    with tempfile.TemporaryDirectory() as d:
        path = os.path.join(d, "s" * 120)
        with pytest.raises(SystemExit, match="path may be too long") as failed:
            server.serve(server.Sidecar(FakeSDK(), "1", "1"), path)
        assert_unlocked(path)
        del failed


def test_stale_socket_is_replaced():
    with tempfile.TemporaryDirectory() as d:
        path = os.path.join(d, "s")
        with socket.socket(socket.AF_UNIX) as dead:
            dead.bind(path)  # closing it leaves the file behind, like a sidecar that was killed
        srv, lock = server.serve(server.Sidecar(FakeSDK(), "2", "1"), path)
        with grpc.insecure_channel("unix:" + path) as channel:
            assert status(fubon_pb2_grpc.SidecarStub(channel)).account == "2"
        srv.stop(0)
        lock.close()


def test_restart_on_the_same_path():
    with tempfile.TemporaryDirectory() as d:
        path = os.path.join(d, "s")
        for account in ("1", "2"):
            srv, lock = server.serve(server.Sidecar(FakeSDK(), account, "1"), path)
            with grpc.insecure_channel("unix:" + path) as channel:
                assert status(fubon_pb2_grpc.SidecarStub(channel)).account == account
            srv.stop(0).wait(T)
            lock.close()


def test_failed_serve_releases_the_path(monkeypatch):
    def boom(*_):
        raise RuntimeError("boom")

    monkeypatch.setattr(server.fubon_pb2_grpc, "add_SidecarServicer_to_server", boom)
    with tempfile.TemporaryDirectory() as d:
        path = os.path.join(d, "s")
        # keep the exception, and with it serve()'s frame, alive: freeing it would close a leaked lock
        with pytest.raises(RuntimeError, match="boom") as failed:
            server.serve(server.Sidecar(FakeSDK(), "1", "1"), path)
        assert_unlocked(path)
        del failed


def test_pick_account():
    def acct(kind, number):
        return SimpleNamespace(account_type=kind, account=number)

    stock, fut1, fut2 = acct("stock", "S1"), acct("futopt", "F1"), acct("futopt", "F2")

    assert server.pick_account([stock, fut1], None) == "F1"
    assert server.pick_account([stock, fut1, fut2], "F2") == "F2"
    assert server.pick_account([fut1], "") == "F1"  # an empty FUBON_ACCOUNT counts as unset
    refused = [([stock], None), ([], None), ([fut1, fut2], None), ([fut1, fut1], None), ([fut1, fut2], "F3"), ([stock, fut1], "S1")]
    for accounts, want in refused:
        with pytest.raises(SystemExit, match="expected exactly one futures account"):
            server.pick_account(accounts, want)


@pytest.fixture
def broker(monkeypatch):
    """Run main() against a fake broker SDK module. Yields the list of SDK objects main() creates."""
    made = []

    class SDK(FakeSDK):
        accounts = [SimpleNamespace(account_type="futopt", account="F1")]

        def __init__(self, *args, **kwargs):
            super().__init__()
            made.append(self)

        def login(self, *args):
            return SimpleNamespace(is_success=True, message="", data=self.accounts)

    sdk_module = SimpleNamespace(FubonSDK=SDK)
    monkeypatch.setitem(sys.modules, "fubon_neo", SimpleNamespace(__version__="fake", sdk=sdk_module))
    monkeypatch.setitem(sys.modules, "fubon_neo.sdk", sdk_module)
    masks = []  # main() must not change the test process's umask, so record what it asks for
    monkeypatch.setattr(server.os, "umask", lambda mask: masks.append(mask) or 0o022)
    with tempfile.TemporaryDirectory() as d:
        for name in ("FUBON_ID", "FUBON_PASSWORD", "FUBON_CERT_PATH", "FUBON_CERT_PASSWORD"):
            monkeypatch.setenv(name, "x")
        monkeypatch.setenv("FUBON_SIDECAR_SOCKET", os.path.join(d, "s"))
        monkeypatch.delenv("FUBON_ACCOUNT", raising=False)
        monkeypatch.delenv("FUBON_URL", raising=False)
        yield SimpleNamespace(made=made, sdk_class=SDK, dir=d, masks=masks)


def test_main_reports_an_unreachable_broker(broker, monkeypatch):
    def unreachable(*_, **__):
        raise ValueError("URL error")

    monkeypatch.setattr(broker.sdk_class, "__init__", unreachable)
    with pytest.raises(SystemExit, match="cannot connect to the broker: URL error"):
        server.main()


def test_main_logs_out_when_the_account_is_ambiguous(broker):
    broker.sdk_class.accounts = [SimpleNamespace(account_type="futopt", account=n) for n in ("F1", "F2")]
    with pytest.raises(SystemExit, match="expected exactly one futures account"):
        server.main()
    assert broker.made[0].logouts == 1
    assert broker.masks == [0o077]  # set before the SDK could write its logs


def test_main_logs_out_when_the_socket_cannot_be_claimed(broker):
    os.chmod(broker.dir, 0o750)
    with pytest.raises(SystemExit, match="closed to group and others"):
        server.main()
    assert broker.made[0].logouts == 1


def test_main_logs_out_on_an_unexpected_error_after_login(broker, monkeypatch):
    def boom(*_):
        raise RuntimeError("boom")

    monkeypatch.setattr(server, "pick_account", boom)
    with pytest.raises(RuntimeError, match="boom"):
        server.main()
    assert broker.made[0].logouts == 1



def test_main_stops_serving_before_logout_on_an_error(broker, monkeypatch):
    def boom(*_):
        raise RuntimeError("boom")

    path = os.path.join(broker.dir, "s")

    def logout(sdk):
        sdk.logouts += 1
        with pytest.raises(BlockingIOError):  # still claimed: a new sidecar must not start yet
            assert_unlocked(path)

    monkeypatch.setattr(broker.sdk_class, "logout", logout)
    monkeypatch.setattr(server.signal, "signal", boom)  # fails after the server has started
    with pytest.raises(RuntimeError, match="boom") as failed:
        server.main()
    assert broker.made[0].logouts == 1
    with socket.socket(socket.AF_UNIX) as probe, pytest.raises(OSError):
        probe.connect(path)
    assert_unlocked(path)
    del failed
