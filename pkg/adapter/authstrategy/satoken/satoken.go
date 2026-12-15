// Package satoken is the serviceaccount-token ClusterAuthStrategy: it creates
// a ServiceAccount, a ClusterRoleBinding and a long-lived token Secret on the
// target cluster, then gives ArgoCD that token.
package satoken

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/kubeconfig"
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

// The labels of a token Secret, next to ManagedByLabel. Other tools make
// Secrets for the same ServiceAccount, and 2 clusters can be 2 names of one API
// server, so only a Secret with all of them is used or deleted for a cluster.
const (
	// TokenLabel holds the ServiceAccount name.
	TokenLabel = "runtime-manager.io/token-for"
	// TokenClusterLabel holds the cluster name. Secrets made before this label
	// existed do not have it, and count as the cluster's own.
	TokenClusterLabel = "runtime-manager.io/token-cluster"
)

// ManagedByLabel with ManagedByValue marks every object satoken creates: the
// ServiceAccount, the ClusterRoleBinding and the token Secrets. Cleanup
// deletes only objects that carry it.
const (
	ManagedByLabel = "app.kubernetes.io/managed-by"
	ManagedByValue = "runtime-manager"
)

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

func clientsetFromKubeconfig(kc []byte) (kubernetes.Interface, error) {
	return kubeconfig.Clientset(kc, 30*time.Second)
}

func (s *saStrategy) Name() string         { return "serviceaccount-token" }
func (s *saStrategy) NeedsBootstrap() bool { return true }

type authConfig struct {
	Namespace   string `json:"namespace"`
	Name        string `json:"name"`
	ClusterRole string `json:"cluster_role"`
}

// config reads the auth config over the defaults.
func (s *saStrategy) config(in adapter.LoginInput) (authConfig, error) {
	return s.parse(in.Cluster.AuthConfig)
}

func (s *saStrategy) parse(config json.RawMessage) (authConfig, error) {
	ac := authConfig{Namespace: s.o.Namespace, Name: s.o.Name, ClusterRole: s.o.ClusterRole}
	if err := adapter.DecodeConfig(config, &ac); err != nil {
		return ac, errors.New("serviceaccount-token: auth.config must be a JSON object with only namespace, name and cluster_role (strings)")
	}
	return ac, nil
}

// ValidateConfig refuses any field but namespace, name and cluster_role.
func (s *saStrategy) ValidateConfig(config json.RawMessage) error {
	_, err := s.parse(config)
	return err
}

// client reads the config and builds the cluster client.
func (s *saStrategy) client(in adapter.LoginInput) (authConfig, kubernetes.Interface, error) {
	if len(in.Kubeconfig) == 0 {
		return authConfig{}, nil, errors.New("serviceaccount-token: an admin kubeconfig is needed")
	}
	ac, err := s.config(in)
	if err != nil {
		return ac, nil, err
	}
	cs, err := s.o.Clientset(in.Kubeconfig)
	if err != nil {
		return ac, nil, fmt.Errorf("serviceaccount-token: kubeconfig: %w", err)
	}
	return ac, cs, nil
}

// Login makes sure the objects exist (creating only what is missing), waits
// for the token and returns it. It reuses the newest token Secret that
// satoken made for this cluster, so a rotation is not undone by the next login.
// in.CA (the endpoint CA the core resolved) wins over the Secret's ca.crt,
// because ArgoCD may reach the API server through a gateway.
func (s *saStrategy) Login(ctx context.Context, in adapter.LoginInput) (argocd.ClusterConfig, error) {
	ac, cs, err := s.client(in)
	if err != nil {
		return argocd.ClusterConfig{}, err
	}
	if err := ensure(ctx, ac, cs); err != nil {
		return argocd.ClusterConfig{}, err
	}
	name, err := newestToken(ctx, cs, ac, in.Cluster.Name)
	if err != nil {
		return argocd.ClusterConfig{}, fmt.Errorf("serviceaccount-token: %w", err)
	}
	if name == "" {
		if name, err = createToken(ctx, cs, ac, in.Cluster.Name); err != nil {
			return argocd.ClusterConfig{}, err
		}
	}
	return s.tokenConfig(ctx, cs, ac, name, in)
}

// Rotate creates a new token Secret and returns the login that uses it. finish
// deletes every other token Secret that satoken made for this cluster,
// but not one without the cluster's label while in.Shared is set. The caller
// calls finish only after ArgoCD accepted the login, so a failed push
// leaves the old token valid. A failed rotation leaves the new Secret; the next
// rotation makes another one and its finish deletes both.
func (s *saStrategy) Rotate(ctx context.Context, in adapter.LoginInput) (argocd.ClusterConfig, adapter.FinishRotation, error) {
	ac, cs, err := s.client(in)
	if err != nil {
		return argocd.ClusterConfig{}, nil, err
	}
	if err := ensure(ctx, ac, cs); err != nil {
		return argocd.ClusterConfig{}, nil, err
	}
	name, err := createToken(ctx, cs, ac, in.Cluster.Name)
	if err != nil {
		return argocd.ClusterConfig{}, nil, err
	}
	cfg, err := s.tokenConfig(ctx, cs, ac, name, in)
	if err != nil {
		return argocd.ClusterConfig{}, nil, err
	}
	finish := func(ctx context.Context) (kept []string, err error) {
		secs, err := tokenSecrets(ctx, cs, ac, in.Cluster.Name)
		if err != nil {
			return nil, fmt.Errorf("serviceaccount-token: %w", err)
		}
		secs = slices.DeleteFunc(secs, func(sec corev1.Secret) bool { return sec.Name == name })
		kept, err = deleteTokens(ctx, cs, ac, secs, in.Shared != "")
		if err != nil {
			return kept, fmt.Errorf("serviceaccount-token: %w", err)
		}
		return kept, nil
	}
	return cfg, finish, nil
}

// Cleanup deletes the token Secrets that satoken made for this cluster, then
// the ClusterRoleBinding and the ServiceAccount, but only those satoken created
// (ManagedByLabel). Both stay while another token Secret of the ServiceAccount
// is there: whoever uses that token would lose its login. They also stay when
// the Secrets cannot be listed. The error names what was kept and why, so the
// offboard reports it. Objects that are already gone are not an error.
//
// While in.Shared is set, it deletes only the Secrets with this cluster's label
// and keeps everything else.
func (s *saStrategy) Cleanup(ctx context.Context, in adapter.LoginInput) error {
	ac, cs, err := s.client(in)
	if err != nil {
		return err
	}
	account := "ServiceAccount " + ac.Namespace + "/" + ac.Name
	secs, err := tokenSecrets(ctx, cs, ac, in.Cluster.Name)
	if err != nil {
		return fmt.Errorf("serviceaccount-token: kept %s: %w", account, err)
	}
	keptTokens, err := deleteTokens(ctx, cs, ac, secs, in.Shared != "")
	if err != nil {
		return fmt.Errorf("serviceaccount-token: kept %s: %w", account, err)
	}
	if in.Shared != "" {
		all := []string{account, "ClusterRoleBinding " + ac.Name}
		for _, n := range keptTokens {
			all = append(all, "token Secret "+n)
		}
		return fmt.Errorf("serviceaccount-token: kept %s: %s", strings.Join(all, ", "), in.Shared)
	}
	other, err := otherToken(ctx, cs, ac, in.Cluster.Name)
	if err != nil {
		return fmt.Errorf("serviceaccount-token: kept %s: %w", account, err)
	}
	if other != "" {
		return fmt.Errorf("serviceaccount-token: kept %s: another login uses it (token Secret %s); ClusterRoleBinding %s is kept too", account, other, ac.Name)
	}
	var kept []string
	crb, err := cs.RbacV1().ClusterRoleBindings().Get(ctx, ac.Name, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
	case err != nil:
		return fmt.Errorf("serviceaccount-token: get ClusterRoleBinding: %w", err)
	case !ours(crb.Labels):
		kept = append(kept, "ClusterRoleBinding "+ac.Name)
	default:
		if err := cs.RbacV1().ClusterRoleBindings().Delete(ctx, ac.Name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("serviceaccount-token: delete ClusterRoleBinding: %w", err)
		}
	}
	sa, err := cs.CoreV1().ServiceAccounts(ac.Namespace).Get(ctx, ac.Name, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
	case err != nil:
		return fmt.Errorf("serviceaccount-token: get ServiceAccount: %w", err)
	case !ours(sa.Labels):
		kept = append(kept, account)
	default:
		if err := cs.CoreV1().ServiceAccounts(ac.Namespace).Delete(ctx, ac.Name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("serviceaccount-token: delete ServiceAccount: %w", err)
		}
	}
	if len(kept) > 0 {
		return fmt.Errorf("serviceaccount-token: kept %s: not created by runtime-manager", strings.Join(kept, ", "))
	}
	return nil
}

// Leftovers names the objects that Login makes with this auth config.
func (s *saStrategy) Leftovers(config json.RawMessage) string {
	ac, err := s.parse(config)
	if err != nil {
		return "a ServiceAccount, a ClusterRoleBinding and a token Secret"
	}
	return fmt.Sprintf("ServiceAccount %s/%s, ClusterRoleBinding %s and a token Secret", ac.Namespace, ac.Name, ac.Name)
}

// ours reports whether satoken created the object with these labels.
func ours(labels map[string]string) bool { return labels[ManagedByLabel] == ManagedByValue }

func (s *saStrategy) tokenConfig(ctx context.Context, cs kubernetes.Interface, ac authConfig, name string, in adapter.LoginInput) (argocd.ClusterConfig, error) {
	sec, err := s.waitToken(ctx, cs, ac, name)
	if err != nil {
		return argocd.ClusterConfig{}, err
	}
	ca := in.CA
	if len(ca) == 0 {
		ca = sec.Data["ca.crt"]
	}
	return argocd.ClusterConfig{
		BearerToken:     string(sec.Data["token"]),
		TLSClientConfig: argocd.TLSClientConfig{CAData: ca, ServerName: in.Cluster.Endpoint.ServerName},
		ProxyURL:        in.Cluster.Endpoint.ProxyURL,
	}, nil
}

// ownToken reports whether satoken made the token Secret with these labels for
// this cluster.
func ownToken(labels map[string]string, ac authConfig, cluster string) bool {
	c := labels[TokenClusterLabel]
	return ours(labels) && labels[TokenLabel] == ac.Name && (c == "" || c == cluster)
}

// deleteTokens deletes own token Secrets of a cluster. When the API server is
// shared, another cluster may log in with one that has no cluster label: those
// stay, and kept names them.
func deleteTokens(ctx context.Context, cs kubernetes.Interface, ac authConfig, secs []corev1.Secret, shared bool) (kept []string, err error) {
	var del []string
	for _, sec := range secs {
		if shared && sec.Labels[TokenClusterLabel] == "" {
			kept = append(kept, ac.Namespace+"/"+sec.Name)
		} else {
			del = append(del, sec.Name)
		}
	}
	for _, name := range del {
		if err := cs.CoreV1().Secrets(ac.Namespace).Delete(ctx, name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			return kept, fmt.Errorf("delete token Secret %s: %w", name, err)
		}
	}
	return kept, nil
}

// tokenSecrets lists the token Secrets that satoken made for this cluster.
func tokenSecrets(ctx context.Context, cs kubernetes.Interface, ac authConfig, cluster string) ([]corev1.Secret, error) {
	list, err := cs.CoreV1().Secrets(ac.Namespace).List(ctx, metav1.ListOptions{LabelSelector: TokenLabel + "=" + ac.Name})
	if err != nil {
		return nil, fmt.Errorf("list token Secrets: %w", err)
	}
	return slices.DeleteFunc(list.Items, func(sec corev1.Secret) bool { return !ownToken(sec.Labels, ac, cluster) }), nil
}

// otherToken returns the name of a token Secret of the ServiceAccount that
// satoken did not make for this cluster, or "" if none: it belongs to another
// cluster or to another tool.
func otherToken(ctx context.Context, cs kubernetes.Interface, ac authConfig, cluster string) (string, error) {
	// The selector keeps the other Secrets of the namespace out of memory.
	list, err := cs.CoreV1().Secrets(ac.Namespace).List(ctx, metav1.ListOptions{FieldSelector: "type=" + string(corev1.SecretTypeServiceAccountToken)})
	if err != nil {
		return "", fmt.Errorf("list token Secrets: %w", err)
	}
	for _, sec := range list.Items {
		if sec.Type == corev1.SecretTypeServiceAccountToken && sec.Annotations[corev1.ServiceAccountNameKey] == ac.Name && !ownToken(sec.Labels, ac, cluster) {
			return sec.Name, nil
		}
	}
	return "", nil
}

// newestToken returns the name of the cluster's newest token Secret, or "" if
// none.
func newestToken(ctx context.Context, cs kubernetes.Interface, ac authConfig, cluster string) (string, error) {
	secs, err := tokenSecrets(ctx, cs, ac, cluster)
	if err != nil || len(secs) == 0 {
		return "", err
	}
	sort.Slice(secs, func(i, j int) bool {
		a, b := secs[i], secs[j]
		if !a.CreationTimestamp.Equal(&b.CreationTimestamp) {
			return b.CreationTimestamp.Before(&a.CreationTimestamp)
		}
		return a.Name > b.Name
	})
	return secs[0].Name, nil
}

// createToken makes a token Secret for the cluster, with a random name, and
// returns the name. A Secret that has the name already is not ours: an error.
func createToken(ctx context.Context, cs kubernetes.Interface, ac authConfig, cluster string) (string, error) {
	var suffix [4]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return "", err
	}
	name := ac.Name + "-token-" + hex.EncodeToString(suffix[:])
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ac.Namespace,
			Labels:      map[string]string{TokenLabel: ac.Name, TokenClusterLabel: cluster, ManagedByLabel: ManagedByValue},
			Annotations: map[string]string{corev1.ServiceAccountNameKey: ac.Name}},
		Type: corev1.SecretTypeServiceAccountToken,
	}
	if _, err := cs.CoreV1().Secrets(ac.Namespace).Create(ctx, sec, metav1.CreateOptions{}); err != nil {
		return "", fmt.Errorf("serviceaccount-token: create token Secret: %w", err)
	}
	return name, nil
}

func ensure(ctx context.Context, ac authConfig, cs kubernetes.Interface) error {
	// What is created here carries ManagedByLabel, so Cleanup deletes it.
	// An object that already exists is reused as it is.
	managed := map[string]string{ManagedByLabel: ManagedByValue}
	sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: ac.Name, Namespace: ac.Namespace, Labels: managed}}
	if _, err := cs.CoreV1().ServiceAccounts(ac.Namespace).Get(ctx, ac.Name, metav1.GetOptions{}); apierrors.IsNotFound(err) {
		if _, err := cs.CoreV1().ServiceAccounts(ac.Namespace).Create(ctx, sa, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("serviceaccount-token: create ServiceAccount: %w", err)
		}
	} else if err != nil {
		return fmt.Errorf("serviceaccount-token: get ServiceAccount: %w", err)
	}
	crb := &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: ac.Name, Labels: managed},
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
	return nil
}

func (s *saStrategy) waitToken(ctx context.Context, cs kubernetes.Interface, ac authConfig, name string) (*corev1.Secret, error) {
	deadline := time.Now().Add(s.o.TokenWait)
	for {
		sec, err := cs.CoreV1().Secrets(ac.Namespace).Get(ctx, name, metav1.GetOptions{})
		if err == nil && len(sec.Data["token"]) > 0 {
			return sec, nil
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("serviceaccount-token: Secret %s/%s has no token after %s", ac.Namespace, name, s.o.TokenWait)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}
