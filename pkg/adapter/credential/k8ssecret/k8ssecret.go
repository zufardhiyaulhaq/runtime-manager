// Package k8ssecret is a CredentialStore backed by Kubernetes Secrets. A ref
// is k8s-secret://<namespace>/<name>/<key>. Only the namespaces named in
// Options are allowed.
package k8ssecret

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

const (
	scheme    = "k8s-secret"
	refFormat = "k8s-secret://<namespace>/<name>/<key>"
)

// requestTimeout bounds every call to the API server, so a stalled API
// server cannot hang the caller (a reconciler pass, for example).
var requestTimeout = 30 * time.Second

// Options configures the store.
type Options struct {
	Clientset kubernetes.Interface
	// Namespaces is the allow list. It must not be empty.
	Namespaces []string
}

type store struct {
	cs      kubernetes.Interface
	allowed map[string]bool
}

// New builds the store. It refuses an empty Namespaces list.
func New(o Options) (adapter.CredentialStore, error) {
	if o.Clientset == nil {
		return nil, errors.New("k8s-secret: clientset is required")
	}
	if len(o.Namespaces) == 0 {
		return nil, errors.New("k8s-secret: namespaces must list at least one namespace")
	}
	s := &store{cs: o.Clientset, allowed: map[string]bool{}}
	for _, n := range o.Namespaces {
		s.allowed[n] = true
	}
	return s, nil
}

// Clientset builds a client from a kubeconfig file. An empty path means
// in-cluster. Every request times out after 30 s.
func Clientset(kubeconfigPath string) (kubernetes.Interface, error) {
	var cfg *rest.Config
	var err error
	if kubeconfigPath == "" {
		cfg, err = rest.InClusterConfig()
	} else {
		cfg, err = clientcmd.BuildConfigFromFlags("", kubeconfigPath)
	}
	if err != nil {
		return nil, fmt.Errorf("k8s-secret: %w", err)
	}
	cfg.Timeout = requestTimeout
	return kubernetes.NewForConfig(cfg)
}

func (s *store) Scheme() string { return scheme }

func (s *store) parse(ref string) (ns, name, key string, err error) {
	rest, ok := strings.CutPrefix(ref, scheme+"://")
	if !ok {
		return "", "", "", fmt.Errorf("k8s-secret: ref %q is not in scheme %s", ref, scheme)
	}
	parts := strings.Split(rest, "/")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return "", "", "", fmt.Errorf("k8s-secret: ref %q must be %s", ref, refFormat)
	}
	if !s.allowed[parts[0]] {
		return "", "", "", fmt.Errorf("k8s-secret: namespace %q is not allowed", parts[0])
	}
	return parts[0], parts[1], parts[2], nil
}

func (s *store) Get(ctx context.Context, ref string) ([]byte, error) {
	ns, name, key, err := s.parse(ref)
	if err != nil {
		return nil, err
	}
	sec, err := s.cs.CoreV1().Secrets(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("k8s-secret: get %s/%s: %w", ns, name, err)
	}
	v, ok := sec.Data[key]
	if !ok {
		return nil, fmt.Errorf("k8s-secret: secret %s/%s has no key %q", ns, name, key)
	}
	return v, nil
}

func (s *store) Put(ctx context.Context, ref string, v []byte) error {
	ns, name, key, err := s.parse(ref)
	if err != nil {
		return err
	}
	api := s.cs.CoreV1().Secrets(ns)
	for range 3 { // retry on a create/update race
		sec, err := api.Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			_, err = api.Create(ctx, &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
				Data:       map[string][]byte{key: v},
			}, metav1.CreateOptions{})
			if apierrors.IsAlreadyExists(err) {
				continue
			}
			return wrap("create", ns, name, err)
		}
		if err != nil {
			return wrap("get", ns, name, err)
		}
		if sec.Data == nil {
			sec.Data = map[string][]byte{}
		}
		sec.Data[key] = v
		_, err = api.Update(ctx, sec, metav1.UpdateOptions{})
		if apierrors.IsConflict(err) {
			continue
		}
		return wrap("update", ns, name, err)
	}
	return fmt.Errorf("k8s-secret: put %s/%s: too many conflicts", ns, name)
}

// Delete removes the key, and the Secret when no key is left. A missing key or
// Secret is not an error.
func (s *store) Delete(ctx context.Context, ref string) error {
	ns, name, key, err := s.parse(ref)
	if err != nil {
		return err
	}
	api := s.cs.CoreV1().Secrets(ns)
	for range 3 {
		sec, err := api.Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return wrap("get", ns, name, err)
		}
		if _, ok := sec.Data[key]; !ok {
			return nil
		}
		delete(sec.Data, key)
		if len(sec.Data) == 0 {
			err = api.Delete(ctx, name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{ResourceVersion: &sec.ResourceVersion}})
			if apierrors.IsNotFound(err) {
				return nil
			}
		} else {
			_, err = api.Update(ctx, sec, metav1.UpdateOptions{})
		}
		if apierrors.IsConflict(err) {
			continue
		}
		return wrap("delete", ns, name, err)
	}
	return fmt.Errorf("k8s-secret: delete %s/%s: too many conflicts", ns, name)
}

func wrap(op, ns, name string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("k8s-secret: %s %s/%s: %w", op, ns, name, err)
}
