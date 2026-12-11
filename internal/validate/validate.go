// Package validate holds the checks that more than one path runs on the same
// kind of data, so every path checks it the same way.
package validate

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/util/validation"
)

// Labels checks label keys and values as Kubernetes does. Cluster labels go
// through it on every path that writes them (a request and an inventory),
// and namespace labels too.
func Labels(labels map[string]string) error {
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if errs := validation.IsQualifiedName(k); len(errs) > 0 {
			return fmt.Errorf("label key %s is not valid: %s", strconv.Quote(k), strings.Join(errs, "; "))
		}
		if errs := validation.IsValidLabelValue(labels[k]); len(errs) > 0 {
			return fmt.Errorf("value of label %s is not valid: %s", strconv.Quote(k), strings.Join(errs, "; "))
		}
	}
	return nil
}

var dnsLabel = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

// DNSLabel reports whether s is a DNS label: a-z, 0-9 and -, at most 63
// characters, starting and ending with a letter or digit.
func DNSLabel(s string) bool {
	return len(s) <= 63 && dnsLabel.MatchString(s)
}
