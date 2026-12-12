package oidc

import (
	"slices"
	"testing"
)

func TestPrincipal(t *testing.T) {
	def := Claims{Subject: "email", Groups: "groups"}
	cases := []struct {
		name    string
		claims  map[string]any
		names   Claims
		subject string
		groups  []string
		wantErr bool
	}{
		{name: "email subject", claims: map[string]any{"email": "alice@example.com", "sub": "123"}, names: def,
			subject: "user:alice@example.com"},
		{name: "default names", claims: map[string]any{"email": "alice@example.com", "groups": []any{"a"}},
			subject: "user:alice@example.com", groups: []string{"a"}},
		{name: "custom subject claim", claims: map[string]any{"preferred_username": "alice", "email": "x@example.com"},
			names: Claims{Subject: "preferred_username", Groups: "groups"}, subject: "user:alice"},
		{name: "custom groups claim", claims: map[string]any{"email": "a@example.com", "roles": []any{"r1", "r2"}},
			names: Claims{Subject: "email", Groups: "roles"}, subject: "user:a@example.com", groups: []string{"r1", "r2"}},
		{name: "missing subject, no fallback to sub", claims: map[string]any{"sub": "123"}, names: def, wantErr: true},
		{name: "empty subject", claims: map[string]any{"email": " "}, names: def, wantErr: true},
		{name: "subject not a string", claims: map[string]any{"email": 42.0}, names: def, wantErr: true},
		{name: "groups absent", claims: map[string]any{"email": "a@example.com"}, names: def, subject: "user:a@example.com"},
		{name: "groups null", claims: map[string]any{"email": "a@example.com", "groups": nil}, names: def, subject: "user:a@example.com"},
		{name: "groups array", claims: map[string]any{"email": "a@example.com", "groups": []any{"g1", "g2"}}, names: def,
			subject: "user:a@example.com", groups: []string{"g1", "g2"}},
		{name: "groups empty array", claims: map[string]any{"email": "a@example.com", "groups": []any{}}, names: def,
			subject: "user:a@example.com", groups: []string{}},
		{name: "groups string", claims: map[string]any{"email": "a@example.com", "groups": "g1"}, names: def, wantErr: true},
		{name: "groups array with a number", claims: map[string]any{"email": "a@example.com", "groups": []any{"g1", 2.0}}, names: def, wantErr: true},
		{name: "email_verified false", claims: map[string]any{"email": "a@example.com", "email_verified": false}, names: def, wantErr: true},
		{name: "email_verified string false", claims: map[string]any{"email": "a@example.com", "email_verified": "false"}, names: def, wantErr: true},
		{name: "email_verified true", claims: map[string]any{"email": "a@example.com", "email_verified": true}, names: def, subject: "user:a@example.com"},
		{name: "email_verified only checked for the email subject", claims: map[string]any{"preferred_username": "alice", "email_verified": false},
			names: Claims{Subject: "preferred_username"}, subject: "user:alice"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p, err := Principal(c.claims, c.names)
			if c.wantErr {
				if err == nil {
					t.Fatalf("want an error, got %+v", p)
				}
				return
			}
			if err != nil {
				t.Fatalf("error: %v", err)
			}
			if p.Subject != c.subject || !slices.Equal(p.Groups, c.groups) || (c.groups != nil) != (p.Groups != nil) || p.CSRFToken != "" {
				t.Errorf("got %+v, want subject %q groups %#v", p, c.subject, c.groups)
			}
		})
	}
}
