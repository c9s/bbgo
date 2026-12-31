package binance

import (
	"bytes"
	"testing"

	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
)

// a key that fails to parse is still a secret, it must not be logged
func TestNew_InvalidEd25519KeyIsNotLogged(t *testing.T) {
	var buf bytes.Buffer
	logger := logrus.StandardLogger()
	out := logger.Out
	logger.SetOutput(&buf)
	defer logger.SetOutput(out)

	for _, key := range []string{
		"not-a-pem-SECRETKEY",
		"-----BEGIN PRIVATE KEY-----\nU0VDUkVUS0VZ\n-----END PRIVATE KEY-----\n",
	} {
		buf.Reset()
		ex := New("", "", key)
		assert.False(t, ex.usingEd25519)
		assert.Contains(t, buf.String(), "failed to parse ed25519 private key")
		assert.NotContains(t, buf.String(), "SECRETKEY")
		assert.NotContains(t, buf.String(), "U0VDUkVUS0VZ")
	}
}
