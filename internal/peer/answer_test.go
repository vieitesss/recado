package peer

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"testing"
	"time"
)

// What BeforeStore marked busy may be stopped as soon as it is released, so the
// Peer has the whole answer by then, whatever the answer is.
func TestAnswerIsCompleteBeforeTheBusyMarkIsReleased(t *testing.T) {
	for _, tc := range []struct {
		name   string
		to     string
		setup  func(t *testing.T, beta *testNode)
		status int
	}{
		{name: "stored", to: "recv-1", status: http.StatusOK},
		{name: "refused", to: "nobody", status: http.StatusUnprocessableEntity},
		{name: "try later", to: "recv-1", status: http.StatusServiceUnavailable, setup: func(t *testing.T, beta *testNode) {
			// A mailbox that cannot be written to.
			if err := os.MkdirAll(beta.st.MailboxPath("recv-1"), 0o700); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			alpha, beta := newPair(t)
			registerAgent(t, beta, "recv-1", "worker")
			if tc.setup != nil {
				tc.setup(t, beta)
			}
			answered := make(chan struct{})
			released := make(chan struct{})
			beta.httpSrv.Handler.(*Server).BeforeStore = func() (func(), error) {
				return func() {
					defer close(released)
					select {
					case <-answered:
					case <-time.After(5 * time.Second):
						t.Error("the busy mark was released before the Peer had the whole answer")
					}
				}, nil
			}

			to := mustPeer(t, alpha, beta)
			config, err := alpha.client().tlsConfig(to)
			if err != nil {
				t.Fatal(err)
			}
			body, err := json.Marshal(wireEnvelope(newEnvelope(t, "sender", tc.to, "hello"), alpha.id, beta.id))
			if err != nil {
				t.Fatal(err)
			}
			status := postAndRead(t, config, "https://"+to.Address+messagePath, body)
			close(answered)
			<-released
			if status != tc.status {
				t.Errorf("status = %d, want %d", status, tc.status)
			}
		})
	}
}

// postAndRead posts body and returns the status once it has read the whole
// answer, or after release gave up on it.
func postAndRead(t *testing.T, config *tls.Config, url string, body []byte) int {
	t.Helper()
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: config}}
	defer client.CloseIdleConnections()
	resp, err := client.Post(url, "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if _, err := io.ReadAll(resp.Body); err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode
}
