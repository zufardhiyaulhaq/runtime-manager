// Package clusterops holds the operations on a cluster after onboarding:
// changing how ArgoCD logs in to it, and rotating its token.
//
// Login material sent with a request lives in the memory of that request. It
// is never stored, logged or put in an audit row.
package clusterops

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/approval"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/clusterlogin"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/onboard"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	api "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

// Error is a failure with its HTTP status.
type Error struct {
	Status int
	Msg    string
	// OperationID is set when the failure ended an Operation; the API returns
	// it as the problem member operation_id.
	OperationID string
}

func (e *Error) Error() string { return e.Msg }

func fail(status int, format string, a ...any) error {
	return &Error{Status: status, Msg: fmt.Sprintf(format, a...)}
}

// Service runs the cluster operations.
type Service struct {
	Store     *store.Store
	Registry  adapter.ArgoCDRegistry
	Login     clusterlogin.Deps
	NewArgoCD func(adapter.ArgoCDInstance) *argocd.Client
	Log       *slog.Logger // optional
	// DetachTimeout bounds the work after the cluster lock is held
	// (optional; 0 means 3 minutes).
	DetachTimeout time.Duration
	// RowTimeout bounds the writes that end such work (optional; 0 means
	// clusterlogin.RowTimeout).
	RowTimeout time.Duration
	// OperationTimeout is reconcile.operation_timeout, for messages (optional).
	OperationTimeout time.Duration
	// Approval decides which offboards and endpoint changes wait for
	// approval. nil: none waits.
	Approval *approval.Service
}

// AuthRequest is PUT /v1/clusters/{c}/argocd-auth. Config replaces the
// cluster's auth config when it is set. Material and Access.Kubeconfig are
// for this request only.
type AuthRequest struct {
	Config   json.RawMessage `json:"config"`
	Material json.RawMessage `json:"material"`
	Access   struct {
		Kubeconfig string `json:"kubeconfig"`
	} `json:"access"`
}

// Input turns the request into login input. The kubeconfig is base64.
func (r AuthRequest) Input() (clusterlogin.Input, error) {
	return DecodeInput(r.Material, r.Access.Kubeconfig)
}

// DecodeInput builds login input from request material and a base64 kubeconfig.
func DecodeInput(material json.RawMessage, kubeconfig string) (clusterlogin.Input, error) {
	in := clusterlogin.Input{Material: material}
	if kubeconfig != "" {
		kc, err := base64.StdEncoding.DecodeString(kubeconfig)
		if err != nil {
			return in, fail(http.StatusBadRequest, "access.kubeconfig is not base64")
		}
		in.Kubeconfig = kc
	}
	return in, nil
}

// detachTimeout is the default Service.DetachTimeout: the calls to ArgoCD, and the
// waits for the cluster row between them. A move to a new server saves the servers
// of its records before and after the create, so it can wait for the row more than
// once, about 90 seconds in all.
const detachTimeout = 2*time.Minute + clusterlogin.RowTimeout

// finishCtx returns a fresh context, bounded by s.RowTimeout, for the writes that
// save a login that ArgoCD has and that end an Operation. So work that used up
// the detach deadline still ends its record.
func (s *Service) finishCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	d := s.RowTimeout
	if d <= 0 {
		d = clusterlogin.RowTimeout
	}
	return context.WithTimeout(context.WithoutCancel(ctx), d)
}

// detach returns a context that the caller going away does not cancel,
// bounded by s.DetachTimeout. Once the lock is held the work talks to ArgoCD:
// stopping halfway would leave the database and ArgoCD apart (ArgoCD may
// have saved a record that the row never learns about).
func (s *Service) detach(ctx context.Context) (context.Context, context.CancelFunc) {
	d := s.DetachTimeout
	if d <= 0 {
		d = detachTimeout
	}
	return context.WithTimeout(context.WithoutCancel(ctx), d)
}

func isNull(b json.RawMessage) bool {
	t := bytes.TrimSpace(b)
	return len(t) == 0 || string(t) == "null"
}

// target is the start of every change of a cluster's login or ArgoCD record.
// It takes the cluster lock, then reads the cluster and checks If-Match, the
// owner of the record (an adopted cluster is 409) and the state. Every side
// effect comes after it, so two operations on one cluster never overlap. The
// caller calls unlock when it is done.
func (s *Service) target(ctx context.Context, name string, ifMatch int64) (cl store.Cluster, unlock func(), err error) {
	cl, unlock, err = s.lock(ctx, name, ifMatch)
	if err != nil {
		return cl, nil, err
	}
	if err := clusterlogin.CheckOwner(cl); err != nil {
		unlock()
		return cl, nil, loginErr(err)
	}
	if cl.State != store.ClusterReady {
		unlock()
		return cl, nil, fail(http.StatusConflict, "cluster %s is %s; this needs a READY cluster", name, cl.State)
	}
	return cl, unlock, nil
}

// lock is target without the checks of the owner and the state.
func (s *Service) lock(ctx context.Context, name string, ifMatch int64) (cl store.Cluster, unlock func(), err error) {
	release, err := s.Store.LockCluster(ctx, name)
	if errors.Is(err, store.ErrBusy) {
		return cl, nil, fail(http.StatusConflict, "%v", err)
	}
	if err != nil {
		return cl, nil, err
	}
	handed := false
	defer func() {
		// Also runs on a panic below: the lock must not leak.
		if !handed {
			release()
		}
	}()
	cl, err = s.Store.GetCluster(ctx, name)
	if err != nil {
		return cl, nil, err
	}
	if cl.RV != ifMatch {
		return cl, nil, store.ErrConflict
	}
	handed = true
	return cl, release, nil
}

// argoCD is a client for the ArgoCD of cl, or a 422 when its instance has no
// token. A change calls it before it makes a login, because that can change the
// cluster itself. The push then checks that the url is still the same.
func (s *Service) argoCD(ctx context.Context, cl store.Cluster) (*argocd.Client, error) {
	inst, err := s.Registry.Get(ctx, cl.ArgoCDInstance)
	if err != nil {
		return nil, fail(http.StatusUnprocessableEntity, "%v", err)
	}
	return s.NewArgoCD(inst), nil
}

// push writes the login to ArgoCD with ac, or returns 409 when the url of the
// instance changed since ac was made. An ErrCleanup error means ArgoCD saved the
// login, but old records of ours at another server could not be listed or
// deleted. That is not a failure of this call, and neither is a record of
// someone else with the same name: push returns the message about them, and the
// caller saves it as last_error with the new login.
func (s *Service) push(ctx context.Context, ac *argocd.Client, cl store.Cluster, cfg api.ClusterConfig) (lastError string, err error) {
	if err := clusterlogin.CheckURLNow(ctx, s.Store, ac); err != nil {
		return "", loginErr(err)
	}
	left, err := clusterlogin.Push(ctx, ac, cl, cl.Endpoint.Server, cfg, clusterlogin.MineOf(ctx, s.Store, cl))
	switch {
	case err == nil, errors.Is(err, clusterlogin.ErrCleanup):
		msg := left.LastError(cl.Name, err)
		if msg != "" && s.Log != nil {
			s.Log.Warn("more than one ArgoCD record of the cluster", "cluster", cl.Name, "err", msg)
		}
		return msg, nil
	case errors.Is(err, clusterlogin.ErrServerTaken), errors.Is(err, clusterlogin.ErrNameTaken):
		return "", fail(http.StatusConflict, "%v", err)
	case errors.Is(err, clusterlogin.ErrSave):
		return "", err
	}
	return "", fail(http.StatusBadGateway, "ArgoCD cluster record: %v", err)
}

func loginErr(err error) error {
	var le *clusterlogin.Error
	if errors.As(err, &le) {
		return fail(le.Status, "%s", le.Msg)
	}
	return err
}

// save stores the new login and the audit row. lastError replaces last_error; nil
// clears an error and leaves a note. ArgoCD has the login already, so save has its
// own time, and it does not compare rv: an inventory re-read moves rv without the
// cluster lock, and a 412 here would hide that ArgoCD has the new login. It writes
// only the login, so what the inventory wrote stays. The state and the endpoint
// change only under the lock. They are checked for the case that the lock was
// lost with its connection, and so is that the cluster is still the one of the call.
func (s *Service) save(ctx context.Context, p adapter.Principal, cl store.Cluster, authConfig json.RawMessage, hash string, lastError *string, action string) (store.Cluster, error) {
	ctx, cancel := s.finishCtx(ctx)
	defer cancel()
	var out store.Cluster
	err := s.Store.InTx(ctx, func(tx *store.Tx) error {
		cur, err := tx.GetClusterForUpdate(cl.Name)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if !cur.SameLife(cl) {
			return fail(http.StatusConflict, "ArgoCD has the new login, but the row was not updated: %v", onboard.Lost(cur, cl, onboard.Made{Record: true}))
		}
		if cur.State != store.ClusterReady || cur.Endpoint != cl.Endpoint {
			return fail(http.StatusConflict, "ArgoCD has the new login, but cluster %s changed during the call and its row was not updated; read it again", cl.Name)
		}
		if out, err = tx.SetClusterLogin(cl.Name, cur.Endpoint, authConfig, hash); err != nil {
			return err
		}
		if lastError != nil {
			if out, err = tx.SetClusterError(cl.Name, *lastError); err != nil {
				return err
			}
		}
		// The audit row holds the cluster as the API shows it: no auth
		// config, no material.
		return tx.Audit(store.AuditEntry{Actor: p.Subject, Action: action, ObjectKind: "cluster", ObjectKey: cl.Name, After: out})
	})
	return out, err
}

// SetAuth changes how ArgoCD logs in to the cluster: a new auth config and/or
// new material, pushed to ArgoCD. A strategy that rotates its own token uses
// Rotate instead.
func (s *Service) SetAuth(ctx context.Context, p adapter.Principal, cluster string, ifMatch int64, req AuthRequest) (store.Cluster, error) {
	cl, unlock, err := s.target(ctx, cluster, ifMatch)
	if err != nil {
		return cl, err
	}
	defer unlock()
	ctx, cancel := s.detach(ctx)
	defer cancel()
	if _, ok := s.Login.Strategies[cl.AuthStrategy].(adapter.TokenRotator); ok {
		return cl, fail(http.StatusConflict, "auth strategy %s rotates its own token: use :rotate-token", cl.AuthStrategy)
	}
	if !isNull(req.Config) {
		// Check it before it can be pushed or saved: a secret in a field
		// the strategy does not know is refused, never stored.
		if err := s.Login.ValidateConfig(cl.AuthStrategy, req.Config); err != nil {
			return cl, loginErr(err)
		}
		cl.AuthConfig = req.Config
	}
	in, err := req.Input()
	if err != nil {
		return cl, err
	}
	ac, err := s.argoCD(ctx, cl)
	if err != nil {
		return cl, err
	}
	res, err := s.Login.Login(ctx, cl, cl.Endpoint, in)
	if err != nil {
		return cl, loginErr(err)
	}
	pushErr, err := s.push(ctx, ac, cl, res.Config)
	if err != nil {
		return cl, err
	}
	var msg *string
	if pushErr != "" {
		msg = &pushErr
	}
	return s.save(ctx, p, cl, cl.AuthConfig, res.RefsHash, msg, "argocd-auth")
}

// RotatedNote starts the text of keptNote, after store.NotePrefix or after an error
// about ArgoCD records.
const RotatedNote = "token rotated; "

// keptNote is the note about the old token Secrets that a rotation kept because
// of shared, or "". It stays on the cluster, so it must be true later too.
func keptNote(kept []string, shared string) string {
	switch len(kept) {
	case 0:
		return ""
	case 1:
		return fmt.Sprintf("%sthe old token Secret %s was kept, because %s; delete it when no cluster logs in with it", store.NotePrefix+RotatedNote, kept[0], shared)
	}
	return fmt.Sprintf("%sthe old token Secrets %s were kept, because %s; delete them when no cluster logs in with them", store.NotePrefix+RotatedNote, strings.Join(kept, ", "), shared)
}

// Rotate makes a new token, pushes it to ArgoCD and only then deletes the old
// ones. If the push fails, the old token stays valid and stays in ArgoCD, and
// the caller can retry. While another live cluster uses the same API server,
// an old one that it may log in with stays, and a note in last_error names it.
func (s *Service) Rotate(ctx context.Context, p adapter.Principal, cluster string, ifMatch int64, in clusterlogin.Input) (store.Cluster, error) {
	cl, unlock, err := s.target(ctx, cluster, ifMatch)
	if err != nil {
		return cl, err
	}
	defer unlock()
	ctx, cancel := s.detach(ctx)
	defer cancel()
	if _, ok := s.Login.Strategies[cl.AuthStrategy].(adapter.TokenRotator); !ok {
		return cl, fail(http.StatusConflict, "auth strategy %s has no token rotation: use PUT argocd-auth", cl.AuthStrategy)
	}
	ac, err := s.argoCD(ctx, cl)
	if err != nil {
		return cl, err
	}
	shared := s.Store.SharedServer(ctx, cl)
	res, finish, err := s.Login.Rotate(ctx, cl, cl.Endpoint, in, shared)
	if err != nil {
		return cl, loginErr(err)
	}
	pushErr, err := s.push(ctx, ac, cl, res.Config)
	if err != nil {
		return cl, err // finish is not called: the old token is still the one in ArgoCD
	}
	// ArgoCD has the new token, so the old ones are dead weight. A failure
	// here must not hide that the rotation worked: save first, report after.
	// But first look if the cluster is still the one of this call: the Secrets with
	// its name can be those of a new cluster. Then save says so.
	var kept []string
	finishErr := clusterlogin.MineOf(ctx, s.Store, cl).Check()
	if finishErr == nil {
		kept, finishErr = finish(ctx)
	}
	msg := keptNote(kept, shared)
	if pushErr != "" { // an error, so it goes first and the prefix goes
		msg = strings.TrimSuffix(pushErr+"; "+strings.TrimPrefix(msg, store.NotePrefix), "; ")
	}
	// The note of an earlier rotation ends here, because this one knows what is
	// left. After a finish that failed it does not know.
	lastError := &msg
	if msg == "" && finishErr != nil {
		lastError = nil
	}
	out, err := s.save(ctx, p, cl, cl.AuthConfig, res.RefsHash, lastError, "rotate-token")
	if err != nil {
		return out, err
	}
	if finishErr != nil {
		return out, fail(http.StatusBadGateway, "token rotated and in ArgoCD, but old tokens were not deleted: %v; rotate again to remove them", finishErr)
	}
	return out, nil
}
