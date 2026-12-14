package satoken

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/conformance"
)

var ctx = context.Background()

// tokenFiller makes the token controller's job: fill the Secret on the nth get.
// A Secret that has a token already keeps it.
func tokenFiller(cs *fake.Clientset, onGet int32) {
	var gets int32
	cs.PrependReactor("get", "secrets", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if atomic.AddInt32(&gets, 1) < onGet {
			return false, nil, nil
		}
		name := a.(k8stesting.GetAction).GetName()
		obj, err := cs.Tracker().Get(corev1.SchemeGroupVersion.WithResource("secrets"), a.GetNamespace(), name)
		if err != nil {
			return true, nil, err
		}
		s := obj.(*corev1.Secret).DeepCopy()
		if len(s.Data["token"]) > 0 {
			return true, s, nil
		}
		s.Data = map[string][]byte{"token": []byte("jwt-1"), "ca.crt": []byte("secret-ca")}
		_ = cs.Tracker().Update(corev1.SchemeGroupVersion.WithResource("secrets"), s, a.GetNamespace())
		return true, s, nil
	})
}

func strategy(cs kubernetes.Interface, wait time.Duration) adapter.ClusterAuthStrategy {
	return New(Options{TokenWait: wait, Clientset: func([]byte) (kubernetes.Interface, error) { return cs, nil }})
}

func login(t *testing.T, s adapter.ClusterAuthStrategy, c adapter.ClusterInfo) (string, []byte) {
	t.Helper()
	cfg, err := s.Login(ctx, adapter.LoginInput{Cluster: c, Kubeconfig: []byte("kubeconfig")})
	if err != nil {
		t.Fatal(err)
	}
	return cfg.BearerToken, cfg.TLSClientConfig.CAData
}

func TestLoginCreatesObjects(t *testing.T) {
	cs := fake.NewSimpleClientset()
	tokenFiller(cs, 1)
	s := strategy(cs, time.Second)
	if s.Name() != "serviceaccount-token" || !s.NeedsBootstrap() {
		t.Fatalf("name/bootstrap = %s %v", s.Name(), s.NeedsBootstrap())
	}
	tok, ca := login(t, s, adapter.ClusterInfo{Name: "c1"})
	if tok != "jwt-1" || string(ca) != "secret-ca" {
		t.Errorf("token %q ca %q", tok, ca)
	}
	if _, err := cs.CoreV1().ServiceAccounts("kube-system").Get(ctx, "argocd-manager", metav1.GetOptions{}); err != nil {
		t.Error(err)
	}
	crb, err := cs.RbacV1().ClusterRoleBindings().Get(ctx, "argocd-manager", metav1.GetOptions{})
	if err != nil || crb.RoleRef.Name != "cluster-admin" || crb.Subjects[0].Name != "argocd-manager" {
		t.Errorf("crb = %+v err %v", crb, err)
	}
	secs := secrets(t, cs)
	if len(secs) != 1 || !tokenName.MatchString(secs[0].Name) || secs[0].Type != corev1.SecretTypeServiceAccountToken || secs[0].Annotations[corev1.ServiceAccountNameKey] != "argocd-manager" {
		t.Errorf("secrets = %+v", secs)
	}
}

func TestLoginIdempotent(t *testing.T) {
	cs := fake.NewSimpleClientset()
	tokenFiller(cs, 1)
	s := strategy(cs, time.Second)
	tok1, _ := login(t, s, adapter.ClusterInfo{Name: "c1"})
	before := len(cs.Actions())
	tok2, _ := login(t, s, adapter.ClusterInfo{Name: "c1"})
	for _, a := range cs.Actions()[before:] {
		if a.GetVerb() == "create" {
			t.Errorf("second login created %s", a.GetResource().Resource)
		}
	}
	if tok1 != tok2 {
		t.Errorf("tokens differ: %s %s", tok1, tok2)
	}
}

func TestLoginWaitsForToken(t *testing.T) {
	cs := fake.NewSimpleClientset()
	tokenFiller(cs, 3)
	tok, _ := login(t, strategy(cs, 5*time.Second), adapter.ClusterInfo{Name: "c1"})
	if tok != "jwt-1" {
		t.Errorf("token = %q", tok)
	}
}

func TestLoginTimeout(t *testing.T) {
	cs := fake.NewSimpleClientset()
	_, err := strategy(cs, 100*time.Millisecond).Login(ctx, adapter.LoginInput{Cluster: adapter.ClusterInfo{Name: "c1"}, Kubeconfig: []byte("k")})
	if err == nil || !strings.Contains(err.Error(), "token") {
		t.Fatalf("err = %v", err)
	}
}

// TestLoginInputCAWins: the core resolves the endpoint CA (ca_data or
// ca_ref) into in.CA; it wins over the Secret's ca.crt, because ArgoCD may
// reach the API server through a gateway. The strategy does not read
// Endpoint.CAData itself.
func TestLoginInputCAWins(t *testing.T) {
	cs := fake.NewSimpleClientset()
	tokenFiller(cs, 1)
	c := adapter.ClusterInfo{Name: "c1", Endpoint: adapter.Endpoint{Server: "https://gw.example.com", CAData: "not base64!", ServerName: "c1.example.com"}}
	cfg, err := strategy(cs, time.Second).Login(ctx, adapter.LoginInput{Cluster: c, Kubeconfig: []byte("k"), CA: []byte("gateway-ca")})
	if err != nil {
		t.Fatal(err)
	}
	if string(cfg.TLSClientConfig.CAData) != "gateway-ca" || cfg.TLSClientConfig.ServerName != "c1.example.com" {
		t.Errorf("tls = %+v", cfg.TLSClientConfig)
	}
}

func TestLoginAuthConfigOverrides(t *testing.T) {
	cs := fake.NewSimpleClientset()
	tokenFiller(cs, 1)
	ac, _ := json.Marshal(map[string]string{"namespace": "ops", "name": "argo", "cluster_role": "argo-limited"})
	login(t, strategy(cs, time.Second), adapter.ClusterInfo{Name: "c1", AuthConfig: ac})
	crb, err := cs.RbacV1().ClusterRoleBindings().Get(ctx, "argo", metav1.GetOptions{})
	if err != nil || crb.RoleRef.Name != "argo-limited" || crb.Subjects[0].Namespace != "ops" {
		t.Errorf("crb = %+v err %v", crb, err)
	}
}

func TestLoginNeedsKubeconfig(t *testing.T) {
	_, err := strategy(fake.NewSimpleClientset(), time.Second).Login(ctx, adapter.LoginInput{Cluster: adapter.ClusterInfo{Name: "c1"}})
	if err == nil || !strings.Contains(err.Error(), "kubeconfig") {
		t.Fatalf("err = %v", err)
	}
}

var (
	_ adapter.TokenRotator = (*saStrategy)(nil)
	_ adapter.Cleaner      = (*saStrategy)(nil)
)

// tokenName is the name of every token Secret that satoken makes.
var tokenName = regexp.MustCompile(`^argocd-manager-token-[0-9a-f]{8}$`)

func secrets(t *testing.T, cs kubernetes.Interface) []corev1.Secret {
	t.Helper()
	list, err := cs.CoreV1().Secrets("kube-system").List(ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return list.Items
}

func secretNames(t *testing.T, cs kubernetes.Interface) []string {
	t.Helper()
	var names []string
	for _, s := range secrets(t, cs) {
		names = append(names, s.Name)
	}
	return names
}

// secretsOf returns the names of the token Secrets of a cluster.
func secretsOf(t *testing.T, cs kubernetes.Interface, cluster string) []string {
	t.Helper()
	var names []string
	for _, s := range secrets(t, cs) {
		if s.Labels["runtime-manager.io/token-cluster"] == cluster {
			names = append(names, s.Name)
		}
	}
	return names
}

// saToken is a token Secret of ServiceAccount argocd-manager.
func saToken(name, token string, labels map[string]string) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kube-system", Labels: labels,
			Annotations: map[string]string{corev1.ServiceAccountNameKey: "argocd-manager"}},
		Type: corev1.SecretTypeServiceAccountToken,
		Data: map[string][]byte{"token": []byte(token), "ca.crt": []byte("ca")},
	}
}

func input(cluster string) adapter.LoginInput {
	return adapter.LoginInput{Cluster: adapter.ClusterInfo{Name: cluster}, Kubeconfig: []byte("k")}
}

func cleanup(s adapter.ClusterAuthStrategy, cluster string) error {
	return s.(adapter.Cleaner).Cleanup(ctx, input(cluster))
}

// account reports whether the ServiceAccount and the ClusterRoleBinding exist.
func account(t *testing.T, cs kubernetes.Interface) (sa, crb bool) {
	t.Helper()
	_, err := cs.CoreV1().ServiceAccounts("kube-system").Get(ctx, "argocd-manager", metav1.GetOptions{})
	_, err2 := cs.RbacV1().ClusterRoleBindings().Get(ctx, "argocd-manager", metav1.GetOptions{})
	for _, e := range []error{err, err2} {
		if e != nil && !apierrors.IsNotFound(e) {
			t.Fatal(e)
		}
	}
	return err == nil, err2 == nil
}

// Another tool may have made a token Secret for the same ServiceAccount, also
// with the plain name <sa>-token or with a part of our labels. Its token is
// never used, and no call deletes it. While it is there, the ServiceAccount
// and the binding stay: it stops working without them.
func TestForeignTokenSecretIsLeftAlone(t *testing.T) {
	for name, labels := range map[string]map[string]string{
		"no label":                  nil,
		"not managed by us":         {TokenLabel: "argocd-manager"},
		"of another ServiceAccount": {ManagedByLabel: ManagedByValue, TokenLabel: "other"},
	} {
		t.Run(name, func(t *testing.T) {
			foreign := saToken("argocd-manager-token", "foreign-jwt", labels)
			cs := fake.NewSimpleClientset(foreign)
			tokenFiller(cs, 1)
			s := strategy(cs, time.Second)
			kept := func(after string) {
				t.Helper()
				got, err := cs.CoreV1().Secrets("kube-system").Get(ctx, foreign.Name, metav1.GetOptions{})
				if err != nil || !reflect.DeepEqual(got, foreign) {
					t.Fatalf("after %s the Secret is %+v, %v; want it unchanged", after, got, err)
				}
			}
			if tok, _ := login(t, s, adapter.ClusterInfo{Name: "c1"}); tok != "jwt-1" {
				t.Errorf("login token = %q, want a new one", tok)
			}
			kept("login")
			tok, finish := rotate(t, s)
			if tok != "jwt-1" {
				t.Errorf("rotated token = %q, want a new one", tok)
			}
			if err := finish(ctx); err != nil {
				t.Fatal(err)
			}
			kept("rotate")
			err := cleanup(s, "c1")
			if err == nil || !strings.Contains(err.Error(), "kept ServiceAccount kube-system/argocd-manager: another login uses it") {
				t.Errorf("cleanup = %v, want it to say what it kept", err)
			}
			kept("cleanup")
			if n := secretNames(t, cs); len(n) != 1 {
				t.Errorf("secrets = %v, want only the foreign one", n)
			}
			if sa, crb := account(t, cs); !sa || !crb {
				t.Errorf("ServiceAccount %v, binding %v; want both kept", sa, crb)
			}
		})
	}
}

// 2 clusters can be 2 names of one API server. They share the ServiceAccount,
// but each has its own token: a rotation or a cleanup of one leaves the login
// of the other as it is. The last cleanup removes everything.
func TestClustersShareOneServiceAccount(t *testing.T) {
	cs := fake.NewSimpleClientset()
	tokenFiller(cs, 1)
	s := strategy(cs, time.Second)
	login(t, s, adapter.ClusterInfo{Name: "c1"})
	login(t, s, adapter.ClusterInfo{Name: "c2"})
	c1, c2 := secretsOf(t, cs, "c1"), secretsOf(t, cs, "c2")
	if len(c1) != 1 || len(c2) != 1 {
		t.Fatalf("token Secrets: c1 %v, c2 %v; want one each", c1, c2)
	}
	_, finish := rotate(t, s)
	if err := finish(ctx); err != nil {
		t.Fatal(err)
	}
	if now := secretsOf(t, cs, "c1"); len(now) != 1 || now[0] == c1[0] {
		t.Errorf("c1 after its rotation = %v, before %v", now, c1)
	}
	if now := secretsOf(t, cs, "c2"); !reflect.DeepEqual(now, c2) {
		t.Errorf("c2 after the rotation of c1 = %v, want %v", now, c2)
	}
	err := cleanup(s, "c1")
	if err == nil || !strings.Contains(err.Error(), "kept ServiceAccount kube-system/argocd-manager: another login uses it") {
		t.Errorf("cleanup of c1 = %v, want it to say what it kept", err)
	}
	if now := secretNames(t, cs); !reflect.DeepEqual(now, c2) {
		t.Errorf("secrets after the cleanup of c1 = %v, want %v", now, c2)
	}
	if sa, crb := account(t, cs); !sa || !crb {
		t.Errorf("ServiceAccount %v, binding %v; want both kept for c2", sa, crb)
	}
	if err := cleanup(s, "c2"); err != nil {
		t.Errorf("cleanup of c2: %v", err)
	}
	if sa, crb := account(t, cs); sa || crb || len(secretNames(t, cs)) != 0 {
		t.Errorf("left: ServiceAccount %v, binding %v, secrets %v", sa, crb, secretNames(t, cs))
	}
}

// A build from before the cluster label made Secrets without it. They count as
// the cluster's own: Login uses the token, and a rotation deletes it.
func TestOwnTokenWithoutClusterLabel(t *testing.T) {
	old := saToken("argocd-manager-token", "old-jwt", map[string]string{ManagedByLabel: ManagedByValue, TokenLabel: "argocd-manager"})
	cs := fake.NewSimpleClientset(old)
	tokenFiller(cs, 1)
	s := strategy(cs, time.Second)
	if tok, _ := login(t, s, adapter.ClusterInfo{Name: "c1"}); tok != "old-jwt" {
		t.Errorf("token = %q, want the one that is there", tok)
	}
	_, finish := rotate(t, s)
	if err := finish(ctx); err != nil {
		t.Fatal(err)
	}
	if n := secretNames(t, cs); len(n) != 1 || n[0] == old.Name {
		t.Errorf("secrets = %v, want only the new one", n)
	}
}

// A Secret that has the name already is not ours, so its token is not used.
func TestTokenNameTakenIsAnError(t *testing.T) {
	cs := fake.NewSimpleClientset()
	tokenFiller(cs, 1)
	cs.PrependReactor("create", "secrets", func(a k8stesting.Action) (bool, runtime.Object, error) {
		sec := a.(k8stesting.CreateAction).GetObject().(*corev1.Secret)
		_ = cs.Tracker().Add(saToken(sec.Name, "foreign-jwt", nil))
		return true, nil, apierrors.NewAlreadyExists(corev1.Resource("secrets"), sec.Name)
	})
	s := strategy(cs, 100*time.Millisecond)
	if cfg, err := s.Login(ctx, input("c1")); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("login = %q, %v; want an error", cfg.BearerToken, err)
	}
	if cfg, _, err := s.(adapter.TokenRotator).Rotate(ctx, input("c1")); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("rotate = %q, %v; want an error", cfg.BearerToken, err)
	}
}

// Without the list of Secrets nobody knows who else uses the ServiceAccount:
// it stays, and the message says why.
func TestCleanupKeepsAccountWhenListIsForbidden(t *testing.T) {
	for name, from := range map[string]int32{"every list": 1, "the second list": 2} {
		t.Run(name, func(t *testing.T) {
			cs := fake.NewSimpleClientset()
			tokenFiller(cs, 1)
			s := strategy(cs, time.Second)
			login(t, s, adapter.ClusterInfo{Name: "c1"})
			var lists atomic.Int32
			deny := true
			cs.PrependReactor("list", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
				if !deny || lists.Add(1) < from {
					return false, nil, nil
				}
				return true, nil, apierrors.NewForbidden(corev1.Resource("secrets"), "", errors.New("no list verb"))
			})
			err := cleanup(s, "c1")
			if err == nil || !strings.Contains(err.Error(), "kept ServiceAccount kube-system/argocd-manager: ") || !strings.Contains(err.Error(), "no list verb") {
				t.Errorf("cleanup = %v, want what it kept and the cause", err)
			}
			if sa, crb := account(t, cs); !sa || !crb {
				t.Errorf("ServiceAccount %v, binding %v; want both kept", sa, crb)
			}
			deny = false
			if err := cleanup(s, "c1"); err != nil {
				t.Errorf("cleanup with the permission: %v", err)
			}
			if sa, crb := account(t, cs); sa || crb {
				t.Errorf("left: ServiceAccount %v, binding %v", sa, crb)
			}
		})
	}
}

func rotate(t *testing.T, s adapter.ClusterAuthStrategy) (string, func(context.Context) error) {
	t.Helper()
	cfg, finish, err := s.(adapter.TokenRotator).Rotate(ctx, adapter.LoginInput{Cluster: adapter.ClusterInfo{Name: "c1"}, Kubeconfig: []byte("k")})
	if err != nil {
		t.Fatal(err)
	}
	return cfg.BearerToken, func(ctx context.Context) error {
		kept, err := finish(ctx)
		if len(kept) != 0 {
			t.Errorf("kept = %v", kept)
		}
		return err
	}
}

// While another live cluster shares the API server, only the Secrets with this
// cluster's label go. One without a cluster label may be the login of the other
// cluster: it stays, with the ServiceAccount and the binding, and is named.
func TestSharedKeepsWhatAnotherClusterMayUse(t *testing.T) {
	const why = "cluster c2 used the same API server then"
	mine := func(name, cluster string) *corev1.Secret {
		l := map[string]string{ManagedByLabel: ManagedByValue, TokenLabel: "argocd-manager"}
		if cluster != "" {
			l[TokenClusterLabel] = cluster
		}
		return saToken(name, name+"-jwt", l)
	}
	cs := fake.NewSimpleClientset(mine("old", ""), mine("of-c1", "c1"), mine("of-c2", "c2"))
	tokenFiller(cs, 1)
	s := strategy(cs, time.Second)
	in := input("c1")
	in.Shared = why
	_, finish, err := s.(adapter.TokenRotator).Rotate(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	kept, err := finish(ctx)
	if err != nil || !reflect.DeepEqual(kept, []string{"kube-system/old"}) {
		t.Errorf("kept = %v, %v", kept, err)
	}
	if n := secretsOf(t, cs, "c1"); len(n) != 1 || n[0] == "of-c1" || len(secretNames(t, cs)) != 3 {
		t.Errorf("secrets after the rotation = %v", secretNames(t, cs))
	}
	err = s.(adapter.Cleaner).Cleanup(ctx, in)
	want := "serviceaccount-token: kept ServiceAccount kube-system/argocd-manager, ClusterRoleBinding argocd-manager, token Secret kube-system/old: " + why
	if err == nil || err.Error() != want {
		t.Errorf("cleanup = %v, want %s", err, want)
	}
	if n := secretNames(t, cs); !reflect.DeepEqual(n, []string{"of-c2", "old"}) {
		t.Errorf("secrets after the cleanup = %v", n)
	}
	if sa, crb := account(t, cs); !sa || !crb {
		t.Errorf("ServiceAccount %v, binding %v; want both kept", sa, crb)
	}
}

// TestRotateFinishKeepsOne: Rotate adds a labelled Secret and leaves the old
// one; finish deletes every other token Secret. A rotation whose finish never
// ran leaves one extra Secret, and the next finish removes it too.
func TestRotateFinishKeepsOne(t *testing.T) {
	cs := fake.NewSimpleClientset()
	tokenFiller(cs, 1)
	s := strategy(cs, time.Second)
	login(t, s, adapter.ClusterInfo{Name: "c1"})
	_, _ = rotate(t, s) // finish never called: the push failed
	_, finish := rotate(t, s)
	if n := len(secretNames(t, cs)); n != 3 {
		t.Fatalf("before finish: %v", secretNames(t, cs))
	}
	if err := finish(ctx); err != nil {
		t.Fatal(err)
	}
	names := secretNames(t, cs)
	if len(names) != 1 || !strings.HasPrefix(names[0], "argocd-manager-token-") {
		t.Fatalf("after finish: %v", names)
	}
	sec, _ := cs.CoreV1().Secrets("kube-system").Get(ctx, names[0], metav1.GetOptions{})
	if sec.Labels[TokenLabel] != "argocd-manager" {
		t.Errorf("labels = %v", sec.Labels)
	}
	if err := finish(ctx); err != nil {
		t.Errorf("second finish: %v", err)
	}
}

func TestCleanupRemovesObjects(t *testing.T) {
	cs := fake.NewSimpleClientset()
	tokenFiller(cs, 1)
	s := strategy(cs, time.Second)
	login(t, s, adapter.ClusterInfo{Name: "c1"})
	_, _ = rotate(t, s)
	in := adapter.LoginInput{Cluster: adapter.ClusterInfo{Name: "c1"}, Kubeconfig: []byte("k")}
	if err := s.(adapter.Cleaner).Cleanup(ctx, in); err != nil {
		t.Fatal(err)
	}
	if n := secretNames(t, cs); len(n) != 0 {
		t.Errorf("secrets left: %v", n)
	}
	if _, err := cs.CoreV1().ServiceAccounts("kube-system").Get(ctx, "argocd-manager", metav1.GetOptions{}); err == nil {
		t.Error("ServiceAccount left")
	}
	if _, err := cs.RbacV1().ClusterRoleBindings().Get(ctx, "argocd-manager", metav1.GetOptions{}); err == nil {
		t.Error("ClusterRoleBinding left")
	}
	if err := s.(adapter.Cleaner).Cleanup(ctx, in); err != nil {
		t.Errorf("second cleanup: %v", err)
	}
}

func TestLoginLabelsWhatItCreates(t *testing.T) {
	cs := fake.NewSimpleClientset()
	tokenFiller(cs, 1)
	login(t, strategy(cs, time.Second), adapter.ClusterInfo{Name: "c1"})
	sa, _ := cs.CoreV1().ServiceAccounts("kube-system").Get(ctx, "argocd-manager", metav1.GetOptions{})
	crb, _ := cs.RbacV1().ClusterRoleBindings().Get(ctx, "argocd-manager", metav1.GetOptions{})
	secs := secrets(t, cs)
	if len(secs) != 1 {
		t.Fatalf("secrets = %+v", secs)
	}
	sec := secs[0]
	if sec.Labels[TokenLabel] != "argocd-manager" || sec.Labels["runtime-manager.io/token-cluster"] != "c1" {
		t.Errorf("token Secret labels = %v", sec.Labels)
	}
	for kind, l := range map[string]map[string]string{"ServiceAccount": sa.Labels, "ClusterRoleBinding": crb.Labels, "Secret": sec.Labels} {
		if l[ManagedByLabel] != ManagedByValue {
			t.Errorf("%s labels = %v", kind, l)
		}
	}
}

// An existing ServiceAccount and ClusterRoleBinding that satoken did not
// create are reused for login, and Cleanup keeps them and says so. The token
// Secret satoken made for it is deleted.
func TestCleanupKeepsObjectsItDidNotCreate(t *testing.T) {
	cs := fake.NewSimpleClientset(
		&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "argocd-manager", Namespace: "kube-system"}},
		&rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "argocd-manager"},
			RoleRef: rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: "cluster-admin"}},
	)
	tokenFiller(cs, 1)
	s := strategy(cs, time.Second)
	if tok, _ := login(t, s, adapter.ClusterInfo{Name: "c1"}); tok != "jwt-1" {
		t.Fatalf("token = %q", tok)
	}
	in := adapter.LoginInput{Cluster: adapter.ClusterInfo{Name: "c1"}, Kubeconfig: []byte("k")}
	err := s.(adapter.Cleaner).Cleanup(ctx, in)
	if err == nil || !strings.Contains(err.Error(), "kept") || !strings.Contains(err.Error(), "not created by runtime-manager") {
		t.Fatalf("cleanup = %v, want a kept report", err)
	}
	if _, err := cs.CoreV1().ServiceAccounts("kube-system").Get(ctx, "argocd-manager", metav1.GetOptions{}); err != nil {
		t.Errorf("ServiceAccount deleted: %v", err)
	}
	if _, err := cs.RbacV1().ClusterRoleBindings().Get(ctx, "argocd-manager", metav1.GetOptions{}); err != nil {
		t.Errorf("ClusterRoleBinding deleted: %v", err)
	}
	if n := secretNames(t, cs); len(n) != 0 {
		t.Errorf("token Secrets left: %v", n)
	}
}

func TestValidateConfigIsStrict(t *testing.T) {
	v, ok := New(Options{}).(adapter.ConfigValidator)
	if !ok {
		t.Fatal("not a ConfigValidator")
	}
	if err := v.ValidateConfig(json.RawMessage(`{"namespace":"ns","name":"n","cluster_role":"r"}`)); err != nil {
		t.Errorf("valid config: %v", err)
	}
	for _, bad := range []string{`{"token":"SENTINEL"}`, `["SENTINEL"]`, `"SENTINEL"`} {
		err := v.ValidateConfig(json.RawMessage(bad))
		if err == nil {
			t.Errorf("%s: accepted", bad)
		} else if strings.Contains(err.Error(), "SENTINEL") {
			t.Errorf("%s: error holds the value: %v", bad, err)
		}
	}
}

func TestSATokenConformance(t *testing.T) {
	old := saToken("old", "old-jwt", map[string]string{ManagedByLabel: ManagedByValue, TokenLabel: "argocd-manager"})
	cs := fake.NewSimpleClientset(old)
	tokenFiller(cs, 1)
	conformance.ClusterAuthStrategy(t, strategy(cs, time.Second), conformance.StrategyFixture{
		Input:     adapter.LoginInput{Cluster: adapter.ClusterInfo{Name: "c1"}, Kubeconfig: []byte("kubeconfig")},
		BadConfig: json.RawMessage(`{"token":"abc"}`),
		SharedKept: func() error {
			if sa, crb := account(t, cs); !sa || !crb {
				return fmt.Errorf("ServiceAccount %v, binding %v", sa, crb)
			}
			_, err := cs.CoreV1().Secrets(old.Namespace).Get(ctx, old.Name, metav1.GetOptions{})
			return err
		},
	})
}

func TestLeftovers(t *testing.T) {
	s := New(Options{}).(adapter.Leftovers)
	for config, want := range map[string]string{
		"":                               "ServiceAccount kube-system/argocd-manager, ClusterRoleBinding argocd-manager and a token Secret",
		`{"namespace":"n","name":"sa1"}`: "ServiceAccount n/sa1, ClusterRoleBinding sa1 and a token Secret",
		`{"token":"CANARY"}`:             "a ServiceAccount, a ClusterRoleBinding and a token Secret",
	} {
		if got := s.Leftovers([]byte(config)); got != want {
			t.Errorf("%s: %q, want %q", config, got, want)
		}
	}
}
