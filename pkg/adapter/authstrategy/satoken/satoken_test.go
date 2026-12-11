package satoken

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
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
	sec, err := cs.CoreV1().Secrets("kube-system").Get(ctx, "argocd-manager-token", metav1.GetOptions{})
	if err != nil || sec.Type != corev1.SecretTypeServiceAccountToken || sec.Annotations[corev1.ServiceAccountNameKey] != "argocd-manager" {
		t.Errorf("secret = %+v err %v", sec, err)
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

func secretNames(t *testing.T, cs kubernetes.Interface) []string {
	t.Helper()
	list, err := cs.CoreV1().Secrets("kube-system").List(ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, s := range list.Items {
		names = append(names, s.Name)
	}
	return names
}

// TestOnboardReusesLegacyTokenName: a Secret named <sa>-token, made by an
// older version without the label, is reused and not duplicated.
func TestOnboardReusesLegacyTokenName(t *testing.T) {
	cs := fake.NewSimpleClientset(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "argocd-manager-token", Namespace: "kube-system"},
		Type:       corev1.SecretTypeServiceAccountToken,
		Data:       map[string][]byte{"token": []byte("legacy-jwt"), "ca.crt": []byte("ca")},
	})
	tok, _ := login(t, strategy(cs, time.Second), adapter.ClusterInfo{Name: "c1"})
	if tok != "legacy-jwt" {
		t.Errorf("token = %q, want the legacy one", tok)
	}
	if names := secretNames(t, cs); len(names) != 1 || names[0] != "argocd-manager-token" {
		t.Errorf("secrets = %v", names)
	}
}

func rotate(t *testing.T, s adapter.ClusterAuthStrategy) (string, func(context.Context) error) {
	t.Helper()
	cfg, finish, err := s.(adapter.TokenRotator).Rotate(ctx, adapter.LoginInput{Cluster: adapter.ClusterInfo{Name: "c1"}, Kubeconfig: []byte("k")})
	if err != nil {
		t.Fatal(err)
	}
	return cfg.BearerToken, finish
}

// TestRotateFinishKeepsOne: Rotate adds a labelled Secret and leaves the old
// one; finish deletes every other token Secret. A rotation whose finish never
// ran leaves one extra Secret, and the next finish removes it too.
func TestRotateFinishKeepsOne(t *testing.T) {
	cs := fake.NewSimpleClientset()
	tokenFiller(cs, 1)
	s := strategy(cs, time.Second)
	login(t, s, adapter.ClusterInfo{Name: "c1"}) // makes argocd-manager-token
	_, _ = rotate(t, s)                          // finish never called: the push failed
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
	sec, _ := cs.CoreV1().Secrets("kube-system").Get(ctx, "argocd-manager-token", metav1.GetOptions{})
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
	cs := fake.NewSimpleClientset()
	tokenFiller(cs, 1)
	conformance.ClusterAuthStrategy(t, strategy(cs, time.Second), conformance.StrategyFixture{
		Input:     adapter.LoginInput{Cluster: adapter.ClusterInfo{Name: "c1"}, Kubeconfig: []byte("kubeconfig")},
		BadConfig: json.RawMessage(`{"token":"abc"}`),
	})
}
