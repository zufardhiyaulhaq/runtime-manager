package reconcile_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
	api "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

// One Application that ArgoCD refuses must not block the other instances of
// its cluster, and its Operation must still time out.
func TestRejectedAppIsPerInstance(t *testing.T) {
	for _, code := range []int{http.StatusBadRequest, http.StatusForbidden} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			e := newEnv(t, config.Reconcile{OperationTimeout: 500 * time.Millisecond})
			e.addon("a", "cascade")
			e.addon("b", "cascade")
			e.argo.RejectApp("c1-a", code)
			opA := e.put("a", nil)
			opB := e.put("b", nil)
			e.start()
			waitFor(t, 5*time.Second, "c1-b applied", func() bool { _, ok := e.app("c1-b"); return ok })
			e.healthy("c1-b")
			waitFor(t, 5*time.Second, "b succeeds", func() bool { return e.op(opB.ID).State == store.OpSucceeded })
			waitFor(t, 5*time.Second, "a fails", func() bool { return e.op(opA.ID).State == store.OpFailed })
			if msg := e.op(opA.ID).Message; !strings.Contains(msg, "rejected") {
				t.Errorf("a message = %q", msg)
			}
			a, _ := e.store.GetInstance(bg, "c1", "a")
			if !strings.Contains(a.LastError, "rejected") {
				t.Errorf("a last_error = %q", a.LastError)
			}
			b, _ := e.store.GetInstance(bg, "c1", "b")
			if b.State != store.StateReady {
				t.Errorf("b state = %s", b.State)
			}
		})
	}
}

// An ArgoCD instance whose token cannot be read must not stop the workers
// of the other instances.
func TestBadCredentialDoesNotStopOtherWorkers(t *testing.T) {
	e := newEnv(t, config.Reconcile{})
	storetest.Exec(t, e.store, `INSERT INTO argocd_instances (name, url, token_ref) VALUES ('a0', 'https://argocd0.example.com', 'db://argocd/a0/token')`)
	e.addon("a", "cascade")
	e.put("a", nil)
	e.start()
	waitFor(t, 5*time.Second, "c1-a applied", func() bool { _, ok := e.app("c1-a"); return ok })
}

// An Application of the same name in another project belongs to someone
// else: the reconciler must not overwrite it.
func TestDoesNotOverwriteForeignApp(t *testing.T) {
	e := newEnv(t, config.Reconcile{})
	foreign := api.Application{}
	foreign.Metadata.Name = "c1-a"
	foreign.Metadata.Namespace = "argocd"
	foreign.Spec.Project = "default"
	foreign.Spec.Source.RepoURL = "https://git.example.com/other.git"
	e.argo.PutApp(foreign)
	e.addon("a", "cascade")
	e.put("a", nil)
	e.start()
	waitFor(t, 5*time.Second, "a last_error", func() bool {
		a, _ := e.store.GetInstance(bg, "c1", "a")
		return strings.Contains(a.LastError, "existing application spec is different")
	})
	if got, _ := e.app("c1-a"); got.Spec.Project != "default" || got.Spec.Source.RepoURL != foreign.Spec.Source.RepoURL {
		t.Fatalf("foreign app overwritten: %+v", got.Spec)
	}
}
