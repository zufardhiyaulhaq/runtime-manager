package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// yamlPaths adds the path of every yaml key under t. A list of structs adds
// "[]" after the list key, so the keys of one item read "inventories[].name".
func yamlPaths(t reflect.Type, prefix string, out *[]string) {
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		tag := f.Tag.Get("yaml")
		name := strings.Split(tag, ",")[0]
		if name == "-" {
			continue
		}
		if name == "" && !strings.Contains(tag, "inline") {
			continue
		}
		path := prefix + name
		if name == "" {
			path = strings.TrimSuffix(prefix, ".")
			yamlPaths(f.Type, prefix, out)
			continue
		}
		ft := f.Type
		list := false
		if ft.Kind() == reflect.Slice && ft.Elem().Kind() == reflect.Struct {
			ft, list = ft.Elem(), true
		}
		if ft.Kind() == reflect.Ptr {
			ft = ft.Elem()
		}
		if ft.Kind() == reflect.Struct && ft != reflect.TypeOf(time.Time{}) {
			next := path + "."
			if list {
				next = path + "[]."
			}
			*out = append(*out, path)
			yamlPaths(ft, next, out)
			continue
		}
		*out = append(*out, path)
	}
}

func TestConfigReferenceComplete(t *testing.T) {
	var paths []string
	yamlPaths(reflect.TypeOf(Config{}), "", &paths)
	// The file-only keys live in the unexported file struct, not in Config.
	paths = append(paths, "database_url_env", "db_key_env")
	if len(paths) < 40 {
		t.Fatalf("walk found only %d keys, the walker is broken: %v", len(paths), paths)
	}
	raw, err := os.ReadFile(filepath.Join("..", "..", "docs", "reference", "configuration.md"))
	if err != nil {
		t.Fatal(err)
	}
	doc := string(raw)
	for _, p := range paths {
		if !strings.Contains(doc, "`"+p+"`") {
			t.Errorf("docs/reference/configuration.md does not document `%s`", p)
		}
	}
}
