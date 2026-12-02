package v3

import (
	"encoding/json"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/testing/httptesting"
	"github.com/c9s/bbgo/pkg/testutil"
)

const (
	// recordedHost replaces the real API host in saved recordings.
	recordedHost = "test-api.com"

	// recordedEmail replaces email addresses in saved recordings.
	recordedEmail = "user@example.com"
)

var emailPattern = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)

// scrubbedFields are the response fields whose string values are masked in
// recordings: addresses, bank labels and member emails.
var scrubbedFields = map[string]string{
	"address":     "test-address",
	"to_address":  "test-address",
	"label":       "test-label",
	"extra_label": "test-label",
	"email":       recordedEmail,
	"from":        recordedEmail,
	"to":          recordedEmail,
}

// scrubJSON masks the scrubbedFields of a JSON document, and any email left.
func scrubJSON(body string) string {
	// UseNumber keeps large ids and timestamps exact when re-encoded
	decoder := json.NewDecoder(strings.NewReader(body))
	decoder.UseNumber()

	var v any
	if err := decoder.Decode(&v); err != nil {
		return emailPattern.ReplaceAllString(body, recordedEmail)
	}

	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			for k, child := range x {
				if s, ok := child.(string); ok && s != "" {
					if mask, ok := scrubbedFields[k]; ok {
						x[k] = mask
						continue
					}
					x[k] = emailPattern.ReplaceAllString(s, recordedEmail)
					continue
				}
				walk(child)
			}
		case []any:
			for _, child := range x {
				walk(child)
			}
		}
	}
	walk(v)

	out, err := json.Marshal(v)
	if err != nil {
		return body
	}
	return string(out)
}

// newRecordedClient returns a client whose HTTP traffic is replayed from
// testdata/<test name>.json, or recorded into it with TEST_HTTP_RECORD=1
// (TEST_HTTP_LIVE=1 hits the API without saving).
//
// Recording needs MAX_API_KEY, MAX_API_SECRET and TEST_MAX=1; point
// MAX_API_BASE_URL at the staging site to record there. Saved recordings
// are scrubbed: the API host is replaced, the signed payload headers are
// dropped, and email addresses, wallet addresses and labels are masked.
//
// Replay matches requests by method and path only, so a test should not
// expect different responses from two calls to the same endpoint.
func newRecordedClient(t *testing.T) (*Client, bool) {
	t.Helper()

	client := NewClient()
	recordFile := "testdata/" + t.Name() + ".json"
	isRecording, saveRecord := httptesting.RunHttpTestWithRecorder(t, client.HttpClient, recordFile)

	key, secret, ok := testutil.IntegrationTestConfigured(t, "MAX")
	if isRecording && !ok {
		t.Skip("MAX api key is not configured, skipping integration test")
	}

	if ok {
		client.Auth(key, secret)
	} else {
		client.Auth("foo", "bar")
	}

	t.Cleanup(func() {
		saveRecord()
		if isRecording && os.Getenv("TEST_HTTP_LIVE") != "1" {
			scrubRecording(t, recordFile)
		}
	})

	return client, isRecording
}

func scrubRecording(t *testing.T, file string) {
	data, err := os.ReadFile(file)
	require.NoError(t, err)

	var entries []map[string]any
	require.NoError(t, json.Unmarshal(data, &entries))

	for _, entry := range entries {
		if req, ok := entry["request"].(map[string]any); ok {
			if rawURL, ok := req["url"].(string); ok {
				if u, err := url.Parse(rawURL); err == nil {
					u.Host = recordedHost
					req["url"] = u.String()
				}
			}

			if header, ok := req["header"].(map[string]any); ok {
				for _, k := range []string{"X-Max-Payload", "X-Max-Signature", "X-Sub-Account"} {
					delete(header, k)
				}
			}

			if body, ok := req["body"].(string); ok {
				req["body"] = scrubJSON(body)
			}
		}

		if resp, ok := entry["response"].(map[string]any); ok {
			if header, ok := resp["header"].(map[string]any); ok {
				delete(header, "Set-Cookie")
			}

			if body, ok := resp["body"].(string); ok {
				resp["body"] = scrubJSON(body)
			}
		}
	}

	out, err := json.MarshalIndent(entries, "", "  ")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(file, append(out, '\n'), 0o600))
}

func TestScrubJSON(t *testing.T) {
	in := `[{"id":9007199254740993,"uuid":"u1","address":"TXYZ","label":"home","from":{"platform":"max","sn":"s1"},"to":"a@b.io","note":"sent by c@d.com","amount":"1.5"}]`
	out := scrubJSON(in)

	var got []map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &got))
	require.Len(t, got, 1)
	assert.Contains(t, out, `"id":9007199254740993`)
	assert.Equal(t, "u1", got[0]["uuid"])
	assert.Equal(t, "test-address", got[0]["address"])
	assert.Equal(t, "test-label", got[0]["label"])
	assert.Equal(t, map[string]any{"platform": "max", "sn": "s1"}, got[0]["from"])
	assert.Equal(t, "user@example.com", got[0]["to"])
	assert.Equal(t, "sent by user@example.com", got[0]["note"])
	assert.Equal(t, "1.5", got[0]["amount"])
}
