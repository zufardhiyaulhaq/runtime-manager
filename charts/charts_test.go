package charts_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The system-namespaces chart must never let ArgoCD prune or delete a
// namespace: removing a namespace from the service stops its management and
// leaves the namespace and its workloads on the cluster.
func TestNamespaceChartKeepsNamespaces(t *testing.T) {
	b, err := os.ReadFile("system-namespaces/templates/namespaces.yaml")
	if err != nil {
		t.Fatal(err)
	}
	tpl := string(b)
	if !strings.Contains(tpl, "kind: Namespace") {
		t.Fatal("the template has no Namespace")
	}
	if n := strings.Count(tpl, "kind: "); n != 1 {
		t.Errorf("the template has %d kinds, want only Namespace", n)
	}
	if !strings.Contains(tpl, "argocd.argoproj.io/sync-options") || !strings.Contains(tpl, "Prune=false,Delete=false") {
		t.Error("the Namespace does not carry sync-options Prune=false,Delete=false")
	}
	// Defence in depth: user annotations under these prefixes are dropped
	// (they can make ArgoCD run the Namespace as a hook and delete it).
	for _, p := range []string{`hasPrefix "argocd.argoproj.io/"`, `hasPrefix "helm.sh/"`} {
		if !strings.Contains(tpl, p) {
			t.Errorf("the template does not drop user annotations with %s", p)
		}
	}
	if !strings.Contains(tpl, `set $ann "argocd.argoproj.io/sync-options" "Prune=false,Delete=false"`) {
		t.Error("the sync-options annotation must be set after the user's annotations are copied")
	}
}

// With helm installed, render the chart and check the result: a given
// annotation of the same key must not win.
func TestNamespaceChartRenders(t *testing.T) {
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm is not installed")
	}
	vals := filepath.Join(t.TempDir(), "values.yaml")
	body := "namespaces:\n  - name: team-a\n    labels: {team: a}\n    annotations: {\"argocd.argoproj.io/sync-options\": \"Prune=true\", \"argocd.argoproj.io/hook\": PostSync, \"argocd.argoproj.io/hook-delete-policy\": HookSucceeded, \"helm.sh/hook\": post-install, \"helm.sh/resource-policy\": delete, note: x}\n  - name: team-b\n"
	if err := os.WriteFile(vals, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(helm, "template", "t", "system-namespaces", "-f", vals).CombinedOutput()
	if err != nil {
		t.Fatalf("helm template: %v\n%s", err, out)
	}
	got := string(out)
	if n := strings.Count(got, "kind: Namespace"); n != 2 {
		t.Errorf("rendered %d Namespaces, want 2\n%s", n, got)
	}
	if n := strings.Count(got, "argocd.argoproj.io/sync-options: Prune=false,Delete=false"); n != 2 {
		t.Errorf("%d Namespaces carry the annotation, want 2\n%s", n, got)
	}
	if strings.Contains(got, "Prune=true") {
		t.Errorf("a given annotation changed sync-options\n%s", got)
	}
	for _, k := range []string{"hook", "hook-delete-policy", "resource-policy", "PostSync", "HookSucceeded", "helm.sh/"} {
		if strings.Contains(got, k) {
			t.Errorf("a reserved annotation (%s) reached the Namespace\n%s", k, got)
		}
	}
	if !strings.Contains(got, "note: x") || !strings.Contains(got, "team: a") {
		t.Errorf("labels or annotations were lost\n%s", got)
	}
}
