package k8ssecret

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A stalled API server must not hang a Get: the clientset has a timeout.
func TestClientsetHasTimeout(t *testing.T) {
	stop := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-stop }))
	defer srv.Close()
	defer close(stop)
	kc := `apiVersion: v1
kind: Config
clusters: [{name: c, cluster: {server: "` + srv.URL + `"}}]
users: [{name: u, user: {token: t}}]
contexts: [{name: x, context: {cluster: c, user: u}}]
current-context: x
`
	path := filepath.Join(t.TempDir(), "kubeconfig")
	if err := os.WriteFile(path, []byte(kc), 0o600); err != nil {
		t.Fatal(err)
	}
	old := requestTimeout
	requestTimeout = 300 * time.Millisecond
	defer func() { requestTimeout = old }()
	cs, err := Clientset(path)
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(Options{Clientset: cs, Namespaces: []string{"a"}})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := s.Get(context.Background(), "k8s-secret://a/name/key")
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("Get worked against a stalled API server")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Get still waits on a stalled API server after 5 s: no timeout")
	}
}
