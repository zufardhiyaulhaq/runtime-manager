// Package adapter holds the public interfaces between the runtime-manager core
// and outside systems. A private build implements them and passes them to
// server.Run with the server.With... options.
package adapter

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

// ClusterInfo is what adapters know about a cluster.
type ClusterInfo struct {
	Name       string
	Labels     map[string]string
	Endpoint   Endpoint
	AuthConfig json.RawMessage
}

// Endpoint is where ArgoCD reaches the cluster's API server.
type Endpoint struct {
	Server        string `json:"server"`
	CAData        string `json:"ca_data,omitempty"`
	ServerName    string `json:"server_name,omitempty"`
	ProxyURL      string `json:"proxy_url,omitempty"`
	ClientCertRef string `json:"client_cert_ref,omitempty"`
	// CARef is a CredentialStore ref to the CA PEM. Use it or CAData, not both.
	CARef string `json:"ca_ref,omitempty"`
}

// CredentialStore keeps secret bytes under refs of the form "<scheme>://<path>".
type CredentialStore interface {
	Scheme() string
	Get(ctx context.Context, ref string) ([]byte, error)
	Put(ctx context.Context, ref string, v []byte) error
	Delete(ctx context.Context, ref string) error
}

// LoginInput is what a ClusterAuthStrategy gets.
type LoginInput struct {
	Cluster ClusterInfo
	// Kubeconfig is nil unless NeedsBootstrap. It comes from outside: read it
	// only with Clientset or RESTConfig of pkg/adapter/kubeconfig.
	Kubeconfig  []byte
	Credentials CredentialStore
	// Material is login material sent with the request (a token, a client
	// key or cert). It lives in the memory of that request only. It is never
	// stored and never logged.
	Material json.RawMessage
	// CA is the resolved CA PEM. The core sets it.
	CA []byte
	// Shared, for Rotate and Cleanup, is why another live cluster may use what
	// the strategy made on this API server ("cluster c2 ... used the same API
	// server then"), or "" when none does. While it is set, the strategy
	// deletes only tokens that it can prove it made for Cluster alone, for
	// example by a label with the cluster's name. It keeps every other token,
	// and the account they belong to.
	Shared string
}

// ClusterAuthStrategy produces the login material ArgoCD uses for a cluster.
type ClusterAuthStrategy interface {
	Name() string
	NeedsBootstrap() bool
	Login(ctx context.Context, in LoginInput) (argocd.ClusterConfig, error)
}

// TokenRotator is an optional part of a ClusterAuthStrategy. Rotate makes a
// new token and returns the login that uses it. The core calls finish only
// after ArgoCD accepted cfg.
type TokenRotator interface {
	Rotate(ctx context.Context, in LoginInput) (cfg argocd.ClusterConfig, finish FinishRotation, err error)
}

// FinishRotation deletes the old tokens of the cluster. kept names those that
// stay because of LoginInput.Shared, also when err is set.
type FinishRotation func(ctx context.Context) (kept []string, err error)

// Cleaner is an optional part of a ClusterAuthStrategy. Cleanup removes what
// the strategy created on the cluster. Its error also says what was kept and
// why, for example because of LoginInput.Shared.
type Cleaner interface {
	Cleanup(ctx context.Context, in LoginInput) error
}

// Leftovers is an optional part of a ClusterAuthStrategy that is a Cleaner.
// Leftovers names what a login with this auth config may have made on the cluster,
// for the message of an offboard that does not go to the cluster: "ServiceAccount
// a/b and a token Secret", for example. The text must not hold a secret.
type Leftovers interface {
	Leftovers(config json.RawMessage) string
}

// ConfigValidator is an optional part of a ClusterAuthStrategy.
// ValidateConfig checks an auth config before the core stores it, at
// onboarding and at PUT argocd-auth. It must refuse fields it does not know
// (DecodeConfig does), so a secret put in the wrong field is never stored.
// Its error must not hold any value from the config.
type ConfigValidator interface {
	ValidateConfig(config json.RawMessage) error
}

// ErrBadConfig is DecodeConfig's error. It holds no value from the config.
var ErrBadConfig = errors.New("auth.config must be a JSON object with only known fields, of the right types")

// DecodeConfig decodes an auth config strictly into v. The config must be a
// JSON object with only fields v has; empty or null leaves v as it is.
func DecodeConfig(config json.RawMessage, v any) error {
	t := bytes.TrimSpace(config)
	if len(t) == 0 || string(t) == "null" {
		return nil
	}
	if t[0] != '{' || !json.Valid(t) {
		return ErrBadConfig
	}
	dec := json.NewDecoder(bytes.NewReader(t))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return ErrBadConfig
	}
	return nil
}

// RefLister is an optional part of a ClusterAuthStrategy. Refs lists the
// CredentialStore refs the strategy reads. The core adds ca_ref and
// client_cert_ref itself.
type RefLister interface {
	Refs(c ClusterInfo) []string
}

// ArgoCDInstance is a resolved ArgoCD instance with its token.
type ArgoCDInstance struct {
	Name      string
	URL       string
	Namespace string
	Token     string
	Status    string
}

// ArgoCDRegistry lists the ArgoCD instances. List may return the instances it
// could resolve together with a non-nil error for the ones it could not.
type ArgoCDRegistry interface {
	List(ctx context.Context) ([]ArgoCDInstance, error)
	Get(ctx context.Context, name string) (ArgoCDInstance, error)
}

// Artifact is where a chart lives.
type Artifact struct {
	RepoURL        string
	Chart          string
	TargetRevision string
}

// ArgoCDOptions are per-version Application settings.
type ArgoCDOptions struct {
	SyncOptions       []string
	IgnoreDifferences []map[string]any
	SyncWave          *int
}

// AddonVersion is the part of a catalog version a Driver needs.
type AddonVersion struct {
	Addon    string
	Version  string
	Artifact Artifact
	ArgoCD   ArgoCDOptions
}

// DriverInput is everything a Driver needs to build one Application.
type DriverInput struct {
	Cluster      ClusterInfo
	Instance     string
	Namespace    string
	AppNamespace string
	Version      AddonVersion
	Values       map[string]any
	Generation   int64
	// ReleaseName is the Helm release name to use. Empty means the
	// instance name. An imported instance keeps the name it had.
	ReleaseName string
}

// Driver turns an instance into an ArgoCD Application. Selected by addons.type.
type Driver interface {
	Type() string
	// Application builds the Application. Its error is shown to viewers and can be
	// stored, so it must hold nothing of in.Values.
	Application(in DriverInput) (argocd.Application, error)
}

// Principal is an authenticated caller.
type Principal struct {
	Subject string
	Groups  []string
	// CSRFToken is set by an Authenticator whose credential a browser sends
	// by itself (a cookie). Then a POST, PUT, PATCH or DELETE must carry it
	// in the X-CSRF-Token header. Empty means no check (a bearer token).
	CSRFToken string
}

// Authenticator recognises a caller. ok=false means "not mine": the next
// Authenticator in the chain is tried. An error ends the chain with a 401,
// and the server logs the error at warn level, so an error must never hold
// the request's credential (a token, a cookie value or a part of one).
type Authenticator interface {
	Name() string
	Authenticate(r *http.Request) (p Principal, ok bool, err error)
}

// Action is what a caller wants to do.
type Action string

const (
	ActionRead          Action = "read"
	ActionWriteInstance Action = "write-instance"
	ActionAdmin         Action = "admin"
	ActionFreeform      Action = "freeform"
)

// Authorizer decides whether a principal may do an action.
type Authorizer interface {
	Allow(p Principal, a Action) bool
}

// ApprovalRequest is what a gate gets when a change needs approval. ApprovalRef
// is the approval_ref that the caller sent with the change, and is empty when
// there is none. CallbackURL is empty when the server has no callback_base_url.
type ApprovalRequest struct {
	OperationID, Kind, Cluster, Instance, Actor, ApprovalRef, Summary, CallbackURL string
}

// ApprovalState is the answer of a gate.
type ApprovalState string

const (
	ApprovalPending  ApprovalState = "pending"
	ApprovalApproved ApprovalState = "approved"
	ApprovalRejected ApprovalState = "rejected"
)

// ApprovalDecision is a gate's answer for one ref.
type ApprovalDecision struct {
	State   ApprovalState
	Message string
}

// ApprovalGate asks an outside system whether a change may go ahead. Request
// returns the gate's own ref for the ticket. Status asks for the decision.
//
// Request can come more than once for the same OperationID: after a call that
// timed out or lost its answer, and from 2 replicas at the same time. It must
// then return the ref of the first ticket and open no second one, also when the
// ticket is already decided. The core keeps only the first ref that it stored,
// so a decision on another ticket has no effect.
//
// A call has 10 seconds and must stop when ctx ends. The calls of one gate in a
// poll come one after another, and the first one that times out ends them until
// the next poll.
type ApprovalGate interface {
	Name() string
	Request(ctx context.Context, r ApprovalRequest) (ref string, err error)
	Status(ctx context.Context, ref string) (ApprovalDecision, error)
}

// CallbackVerifier is optional: a gate that takes callbacks checks them.
// VerifyCallback checks the headers and body of a callback and returns the ref
// and the decision in it. It must fail when the signature is wrong or now is
// too far from the timestamp.
type CallbackVerifier interface {
	VerifyCallback(header http.Header, body []byte, now time.Time) (ref string, d ApprovalDecision, err error)
}

// Event is one thing that happened in runtime-manager. Data holds ids, names,
// states, a message, generations and an API path. It never holds values,
// operation params or secrets. The JSON form is the body a webhook gets.
type Event struct {
	ID      string          `json:"id"`
	Type    string          `json:"type"`
	Time    time.Time       `json:"time"`
	Subject EventSubject    `json:"subject"`
	Data    json.RawMessage `json:"data"`
}

// EventSubject is the object an event is about, for example kind "cluster"
// and key "c1".
type EventSubject struct {
	Kind string `json:"kind"`
	Key  string `json:"key"`
}

// EventSink sends events to an outside system. Send returns nil only when
// the system took the event. The core retries a failed event later, so the
// same event may come more than once: a receiver uses Event.ID to drop
// repeats. Send must stop when ctx ends. Its error must not hold a secret or
// the body of an answer.
type EventSink interface {
	Name() string
	Send(ctx context.Context, e Event) error
}

// InventoryCluster is what an inventory knows about a cluster: the facts the
// core needs to onboard it. Name is the cluster name. Endpoint uses only
// Server, CAData, ServerName and ProxyURL; the refs (CARef, ClientCertRef)
// are not read. The core checks the data: the name must be the one asked for
// (Get), every name in a List is set and used once, Endpoint.Server is set,
// and Labels are valid Kubernetes labels.
type InventoryCluster struct {
	Name     string
	Labels   map[string]string
	Endpoint Endpoint
	// HasKubeconfig says that the inventory can give the admin kubeconfig of
	// this cluster (see KubeconfigSource). It is only a hint for the UI.
	HasKubeconfig bool
}

// ErrNotFound is what ClusterInventory.Get returns, wrapped or not, for a
// cluster the inventory does not know. Check it with errors.Is.
var ErrNotFound = errors.New("not found")

// ClusterInventory is a lookup of clusters in an outside system. It returns
// data only. The core decides what to do with it. Both methods must stop
// when ctx ends. An error must not hold a secret or the body of an answer.
type ClusterInventory interface {
	Name() string
	Get(ctx context.Context, name string) (InventoryCluster, error)
	List(ctx context.Context) ([]InventoryCluster, error)
}

// KubeconfigSource is a ClusterInventory that also has admin kubeconfigs. The
// core asks for one only when it must log in to the cluster: at the onboarding,
// at a new token or a new address, and at the offboarding. It keeps it in memory
// for that action, and never stores it.
//
// Kubeconfig returns ErrNotFound, wrapped or not, when the inventory has none
// for the cluster. It must stop when ctx ends. An error must not hold a secret
// or the body of an answer.
type KubeconfigSource interface {
	Kubeconfig(ctx context.Context, name string) ([]byte, error)
}

// CatalogFile is one file of a catalog source. Path is relative to the
// source's root and uses "/" between parts. Data is the file content.
type CatalogFile struct {
	Path string
	Data []byte
}

// CatalogSnapshot is the content of a catalog source at one revision.
type CatalogSnapshot struct {
	Revision string
	Files    []CatalogFile
}

// CatalogSource reads catalog files from an outside system. It returns raw
// files only. The core parses, checks and applies them.
//
// Fetch returns the current revision and every file under the source's
// root. When the current revision equals since, Fetch returns changed ==
// false, the snapshot holds only the revision and Files is nil. A source
// with no content (for example a missing branch or an empty repository) is
// an error, not an empty snapshot. Fetch must stop when ctx ends. An error
// must not hold a secret or the body of an answer.
type CatalogSource interface {
	Name() string
	Fetch(ctx context.Context, since string) (snap CatalogSnapshot, changed bool, err error)
}
