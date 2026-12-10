// Package satoken is the serviceaccount-token ClusterAuthStrategy: it creates
// a ServiceAccount, a ClusterRoleBinding and a long-lived token Secret on the
// target cluster, then gives ArgoCD that token.
package satoken

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

// Options are the defaults; a cluster's auth config may override
// namespace, name and cluster_role.
type Options struct {
	Namespace   string
	Name        string
	ClusterRole string
	TokenWait   time.Duration
	// Clientset builds a client from a kubeconfig; tests inject a fake.
	Clientset func(kubeconfig []byte) (kubernetes.Interface, error)
}

type saStrategy struct{ o Options }

// New returns the strategy with defaults kube-system/argocd-manager,
// cluster-admin and a 30 s token wait.
func New(o Options) adapter.ClusterAuthStrategy {
	if o.Namespace == "" {
		o.Namespace = "kube-system"
	}
	if o.Name == "" {
		o.Name = "argocd-manager"
	}
	if o.ClusterRole == "" {
		o.ClusterRole = "cluster-admin"
	}
	if o.TokenWait == 0 {
		o.TokenWait = 30 * time.Second
	}
	if o.Clientset == nil {
		o.Clientset = clientsetFromKubeconfig
	}
	return &saStrategy{o: o}
}

func clientsetFromKubeconfig(kubeconfig []byte) (kubernetes.Interface, error) {
	cfg, err := clientcmd.RESTConfigFromKubeConfig(kubeconfig)
	if err != nil {
		return nil, err
	}
	cfg.Timeout = 30 * time.Second
	return kubernetes.NewForConfig(cfg)
}

func (s *saStrategy) Name() string         { return "serviceaccount-token" }
func (s *saStrategy) NeedsBootstrap() bool { return true }

type authConfig struct {
	Namespace   string `json:"namespace"`
	Name        string `json:"name"`
	ClusterRole string `json:"cluster_role"`
}

// Login makes sure the objects exist (creating only what is missing), waits
// for the token and returns it. The endpoint CA wins over the Secret's
// ca.crt, because ArgoCD may reach the API server through a gateway.
func (s *saStrategy) Login(ctx context.Context, in adapter.LoginInput) (argocd.ClusterConfig, error) {
	if len(in.Kubeconfig) == 0 {
		return argocd.ClusterConfig{}, errors.New("serviceaccount-token: an admin kubeconfig is needed")
	}
	ac := authConfig{Namespace: s.o.Namespace, Name: s.o.Name, ClusterRole: s.o.ClusterRole}
	if len(in.Cluster.AuthConfig) > 0 {
		if err := json.Unmarshal(in.Cluster.AuthConfig, &ac); err != nil {
			return argocd.ClusterConfig{}, fmt.Errorf("serviceaccount-token: auth config: %w", err)
		}
	}
	cs, err := s.o.Clientset(in.Kubeconfig)
	if err != nil {
		return argocd.ClusterConfig{}, fmt.Errorf("serviceaccount-token: kubeconfig: %w", err)
	}
	if err := ensure(ctx, ac, cs); err != nil {
		return argocd.ClusterConfig{}, err
	}
	sec, err := s.waitToken(ctx, cs, ac)
	if err != nil {
		return argocd.ClusterConfig{}, err
	}
	cfg := argocd.ClusterConfig{
		BearerToken:     string(sec.Data["token"]),
		TLSClientConfig: argocd.TLSClientConfig{CAData: sec.Data["ca.crt"], ServerName: in.Cluster.Endpoint.ServerName},
		ProxyURL:        in.Cluster.Endpoint.ProxyURL,
	}
	if in.Cluster.Endpoint.CAData != "" {
		ca, err := base64.StdEncoding.DecodeString(in.Cluster.Endpoint.CAData)
		if err != nil {
			return argocd.ClusterConfig{}, fmt.Errorf("serviceaccount-token: endpoint ca_data is not base64: %w", err)
		}
		cfg.TLSClientConfig.CAData = ca
	}
	return cfg, nil
}

func ensure(ctx context.Context, ac authConfig, cs kubernetes.Interface) error {
	sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: ac.Name, Namespace: ac.Namespace}}
	if _, err := cs.CoreV1().ServiceAccounts(ac.Namespace).Get(ctx, ac.Name, metav1.GetOptions{}); apierrors.IsNotFound(err) {
		if _, err := cs.CoreV1().ServiceAccounts(ac.Namespace).Create(ctx, sa, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("serviceaccount-token: create ServiceAccount: %w", err)
		}
	} else if err != nil {
		return fmt.Errorf("serviceaccount-token: get ServiceAccount: %w", err)
	}
	crb := &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: ac.Name},
		RoleRef:    rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: ac.ClusterRole},
		Subjects:   []rbacv1.Subject{{Kind: "ServiceAccount", Name: ac.Name, Namespace: ac.Namespace}},
	}
	if _, err := cs.RbacV1().ClusterRoleBindings().Get(ctx, ac.Name, metav1.GetOptions{}); apierrors.IsNotFound(err) {
		if _, err := cs.RbacV1().ClusterRoleBindings().Create(ctx, crb, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("serviceaccount-token: create ClusterRoleBinding: %w", err)
		}
	} else if err != nil {
		return fmt.Errorf("serviceaccount-token: get ClusterRoleBinding: %w", err)
	}
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: ac.Name + "-token", Namespace: ac.Namespace,
			Annotations: map[string]string{corev1.ServiceAccountNameKey: ac.Name}},
		Type: corev1.SecretTypeServiceAccountToken,
	}
	if _, err := cs.CoreV1().Secrets(ac.Namespace).Get(ctx, sec.Name, metav1.GetOptions{}); apierrors.IsNotFound(err) {
		if _, err := cs.CoreV1().Secrets(ac.Namespace).Create(ctx, sec, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("serviceaccount-token: create token Secret: %w", err)
		}
	} else if err != nil {
		return fmt.Errorf("serviceaccount-token: get token Secret: %w", err)
	}
	return nil
}

func (s *saStrategy) waitToken(ctx context.Context, cs kubernetes.Interface, ac authConfig) (*corev1.Secret, error) {
	deadline := time.Now().Add(s.o.TokenWait)
	for {
		sec, err := cs.CoreV1().Secrets(ac.Namespace).Get(ctx, ac.Name+"-token", metav1.GetOptions{})
		if err == nil && len(sec.Data["token"]) > 0 {
			return sec, nil
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("serviceaccount-token: Secret %s/%s-token has no token after %s", ac.Namespace, ac.Name, s.o.TokenWait)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}
