package nschart

import (
	"os"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestVersionMatchesChart keeps Version in step with the chart in this repo.
func TestVersionMatchesChart(t *testing.T) {
	raw, err := os.ReadFile("../../charts/system-namespaces/Chart.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var c struct {
		Name    string `yaml:"name"`
		Version string `yaml:"version"`
	}
	if err := yaml.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	if c.Version != Version {
		t.Errorf("Chart.yaml version = %q, nschart.Version = %q; bump them together", c.Version, Version)
	}
	if c.Name != AddonName {
		t.Errorf("Chart.yaml name = %q, nschart.AddonName = %q", c.Name, AddonName)
	}
}

func TestDefault(t *testing.T) {
	want := Chart{RepoURL: DefaultRepoURL, Chart: "system-namespaces", TargetRevision: Version}
	if got := Default(); got != want {
		t.Errorf("Default() = %+v, want %+v", got, want)
	}
}
