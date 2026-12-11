package k8ssecret_test

import (
	"context"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/conformance"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/credential/k8ssecret"
)

func TestK8sSecretConformance(t *testing.T) {
	s, err := k8ssecret.New(k8ssecret.Options{Clientset: fake.NewSimpleClientset(), Namespaces: []string{"rm-e2e"}})
	if err != nil {
		t.Fatal(err)
	}
	conformance.CredentialStore(t, s, func(n string) string { return "k8s-secret://rm-e2e/" + n + "/key" })
}

func TestK8sSecretBadRef(t *testing.T) {
	s, _ := k8ssecret.New(k8ssecret.Options{Clientset: fake.NewSimpleClientset(), Namespaces: []string{"a"}})
	_, err := s.Get(context.Background(), "k8s-secret://a/name")
	if err == nil || !strings.Contains(err.Error(), "k8s-secret://<namespace>/<name>/<key>") {
		t.Fatalf("err = %v, want the ref format", err)
	}
}

func TestK8sSecretNamespaceNotAllowed(t *testing.T) {
	s, _ := k8ssecret.New(k8ssecret.Options{Clientset: fake.NewSimpleClientset(), Namespaces: []string{"a"}})
	ctx := context.Background()
	if _, err := s.Get(ctx, "k8s-secret://b/n/k"); err == nil {
		t.Error("get in b: want error")
	}
	if err := s.Put(ctx, "k8s-secret://b/n/k", []byte("x")); err == nil {
		t.Error("put in b: want error")
	}
	if err := s.Delete(ctx, "k8s-secret://b/n/k"); err == nil {
		t.Error("delete in b: want error")
	}
}

func TestK8sSecretNeedsNamespaces(t *testing.T) {
	if _, err := k8ssecret.New(k8ssecret.Options{Clientset: fake.NewSimpleClientset()}); err == nil {
		t.Fatal("want error for empty namespaces")
	}
}

func TestK8sSecretDeleteKeepsOtherKeys(t *testing.T) {
	cs := fake.NewSimpleClientset()
	s, _ := k8ssecret.New(k8ssecret.Options{Clientset: cs, Namespaces: []string{"a"}})
	ctx := context.Background()
	_ = s.Put(ctx, "k8s-secret://a/n/k1", []byte("1"))
	_ = s.Put(ctx, "k8s-secret://a/n/k2", []byte("2"))
	if err := s.Delete(ctx, "k8s-secret://a/n/k1"); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Get(ctx, "k8s-secret://a/n/k2"); err != nil || string(got) != "2" {
		t.Fatalf("k2 = %q, %v", got, err)
	}
	if err := s.Delete(ctx, "k8s-secret://a/n/k2"); err != nil {
		t.Fatal(err)
	}
	list, _ := cs.CoreV1().Secrets("a").List(ctx, metav1.ListOptions{})
	if len(list.Items) != 0 {
		t.Errorf("secrets left = %d, want 0", len(list.Items))
	}
	// deleting a missing key is not an error
	if err := s.Delete(ctx, "k8s-secret://a/n/k2"); err != nil {
		t.Errorf("delete missing: %v", err)
	}
}
