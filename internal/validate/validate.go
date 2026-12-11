// Package validate holds the checks that more than one path runs on the same
// kind of data, so every path checks it the same way.
package validate

import (
	"fmt"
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
