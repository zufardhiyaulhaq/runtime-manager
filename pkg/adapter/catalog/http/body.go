package http

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// checkBody refuses what encoding/json changes with no error: it keeps the
// last of 2 equal keys, and puts U+FFFD in place of bytes that are not UTF-8
// and of half a surrogate pair. The core refuses them in a git file, but it
// would not see them here.
//
// body must be a correct JSON object. files is the number of addons, versions
// and overlays in it, which is the number of files that it becomes.
//
// It reads the body once and builds no tree: it holds only the keys of the
// objects that are open.
func checkBody(body []byte) (files int, err error) {
	s := scanner{b: body}
	err = s.value()
	return s.files, err
}

type scanner struct {
	b     []byte
	i     int      // the next byte to read
	path  []step   // where the value that is read now is
	keys  [][]byte // the keys of each open object, the outer one first
	files int
}

// step is a field of an object, or an element of a list.
type step struct {
	key   []byte // of a field
	index int    // of an element, from 0
	start int    // of an element: its first byte; 0 for a field
}

// value reads one value. After an error, path is the place of the error.
func (s *scanner) value() error {
	switch s.next() {
	case '{':
		return s.object()
	case '[':
		return s.list()
	case '"':
		_, err := s.text()
		return err
	}
	for !strings.ContainsRune(",]} \t\r\n", rune(s.b[s.i])) { // a number, true, false or null
		s.i++
	}
	return nil
}

// next skips spaces and gives the next byte, which stays unread.
func (s *scanner) next() byte {
	for strings.IndexByte(" \t\r\n", s.b[s.i]) >= 0 {
		s.i++
	}
	return s.b[s.i]
}

func (s *scanner) object() error {
	first := len(s.keys)
	s.i++
	for s.next() != '}' {
		if s.b[s.i] == ',' {
			s.i++
			s.next()
		}
		key, err := s.text()
		if err != nil {
			return err
		}
		s.keys = append(s.keys, key)
		s.next()
		s.i++ // the colon
		s.path = append(s.path, step{key: key})
		if err := s.value(); err != nil {
			return err
		}
		s.path = s.path[:len(s.path)-1]
	}
	s.i++
	keys := s.keys[first:]
	slices.SortFunc(keys, bytes.Compare)
	for i := 1; i < len(keys); i++ {
		if bytes.Equal(keys[i-1], keys[i]) {
			return s.twice(keys[i])
		}
	}
	s.keys = s.keys[:first]
	return nil
}

func (s *scanner) list() error {
	isFiles := s.listOfFiles()
	s.i++
	for n := 0; s.next() != ']'; n++ {
		if s.b[s.i] == ',' {
			s.i++
			s.next()
		}
		if isFiles {
			s.files++
		}
		s.path = append(s.path, step{index: n, start: s.i})
		if err := s.value(); err != nil {
			return err
		}
		s.path = s.path[:len(s.path)-1]
	}
	s.i++
	return nil
}

// text reads a string and gives its content.
func (s *scanner) text() ([]byte, error) {
	start, escaped := s.i+1, false
	for s.i++; s.b[s.i] != '"'; s.i++ {
		if s.b[s.i] != '\\' {
			continue
		}
		escaped = true
		s.i++
		if s.b[s.i] != 'u' {
			continue
		}
		r := s.hex()
		if !utf16.IsSurrogate(r) {
			continue
		}
		if s.b[s.i+1] == '\\' && s.b[s.i+2] == 'u' {
			s.i += 2
			if utf16.DecodeRune(r, s.hex()) != utf8.RuneError {
				continue
			}
		}
		return nil, s.fail(`a text has a \u escape that is half of a surrogate pair`)
	}
	raw := s.b[start:s.i]
	s.i++
	if !utf8.Valid(raw) {
		return nil, s.fail("a text is not valid UTF-8")
	}
	if escaped {
		var out string
		_ = json.Unmarshal(s.b[start-1:s.i], &out) // it is correct JSON
		return []byte(out), nil
	}
	return raw, nil
}

// hex reads the 4 digits after the "u" of an escape.
func (s *scanner) hex() rune {
	n, _ := strconv.ParseUint(string(s.b[s.i+1:s.i+5]), 16, 16)
	s.i += 4
	return rune(n)
}

// listOfFiles says if path is a list of addons, versions or overlays.
func (s *scanner) listOfFiles() bool {
	switch p := s.path; len(p) {
	case 1:
		return string(p[0].key) == "addons"
	case 3:
		return string(p[0].key) == "addons" && p[1].start > 0 && listFields[string(p[2].key)] != ""
	}
	return false
}

// listFields gives the word for an element of the lists of an addon.
var listFields = map[string]string{"versions": "version", "overlays": "overlay"}

// schemaNames are the field names of the contract that an error may show. Any
// other key comes from the author of the catalog, and an error does not show
// it.
var schemaNames = []string{"revision", "addons",
	"name", "category", "type", "target_namespace", "depends_on", "allow_freeform_values", "install_selector", "uninstall_policy", "versions", "overlays",
	"version", "artifact", "default_values", "values_schema", "k8s_min", "k8s_max", "argocd", "requires_secrets", "status",
	"selector", "priority", "values"}

// fail gives an error with the place of the value that is read now.
func (s *scanner) fail(rule string) error {
	at, _ := s.place()
	return errors.New(at + rule)
}

// twice is the error for a key that is twice in the object that is read now.
func (s *scanner) twice(key []byte) error {
	at, inside := s.place()
	if !inside && slices.Contains(schemaNames, string(key)) {
		return fmt.Errorf("%sthe key %q is set twice", at, key)
	}
	return errors.New(at + "a key is set twice")
}

// place says where path is, down to a field of the answer, an addon, a
// version or an overlay. inside is true when path goes into such a field.
func (s *scanner) place() (at string, inside bool) {
	p := s.path
	if len(p) < 2 || string(p[0].key) != "addons" || p[1].start == 0 {
		at = "the answer: "
	} else {
		at = s.element("addon", "name", p[1])
		p = p[2:]
		if len(p) >= 2 && listFields[string(p[0].key)] != "" && p[1].start > 0 {
			what, key := listFields[string(p[0].key)], "name"
			if what == "version" {
				key = "version"
			}
			at += s.element(what, key, p[1])
			p = p[2:]
		}
	}
	if len(p) > 0 && slices.Contains(schemaNames, string(p[0].key)) {
		at += fmt.Sprintf("%q: ", p[0].key)
	}
	return at, len(p) > 0
}

// element names an element of a list, or gives its number when it has no
// good name.
func (s *scanner) element(what, key string, e step) string {
	var fields object
	_ = json.NewDecoder(bytes.NewReader(s.b[e.start:])).Decode(&fields)
	name, err := text(fields, key)
	if err != nil {
		return fmt.Sprintf("%s %d of the list: ", what, e.index+1)
	}
	return fmt.Sprintf("%s %.100q: ", what, name)
}
