/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package rbacsync

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	rbacv1 "k8s.io/api/rbac/v1"
)

// repoRoot walks up from the package directory until it finds the go.mod that
// marks the module root.
func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("could not locate repository root (no go.mod found)")
		}
		dir = parent
	}
}

// TestChartClusterRoleCoversGeneratedRole is the guard against the RBAC drift
// that shipped in chart 0.10.0: the chart template is hand-maintained and
// controller-gen does not touch it, so a new +kubebuilder:rbac marker lands in
// config/rbac/role.yaml while the chart users install stays behind. The
// controller suite cannot catch this — envtest's client has admin rights and
// never consults RBAC.
func TestChartClusterRoleCoversGeneratedRole(t *testing.T) {
	generated, chart, err := Load(repoRoot(t))
	if err != nil {
		t.Fatalf("load cluster roles: %v", err)
	}

	generatedRules, err := ParseRules(generated)
	if err != nil {
		t.Fatalf("parse %s: %v", GeneratedRolePath, err)
	}
	chartRules, err := ParseRules(chart)
	if err != nil {
		t.Fatalf("parse %s: %v", ChartRolePath, err)
	}

	missing := Missing(Permissions(generatedRules), Permissions(chartRules))
	if len(missing) > 0 {
		var b strings.Builder
		for _, perm := range missing {
			b.WriteString("\n  " + perm.String())
		}
		t.Fatalf("%s is missing %d permission(s) granted by %s:%s\n\nRun `make sync-helm-rbac`.",
			ChartRolePath, len(missing), GeneratedRolePath, b.String())
	}
}

// TestSyncIsIdempotent asserts the generator is a fixed point on the committed
// tree, so `make manifests` never leaves an unexpected diff behind.
func TestSyncIsIdempotent(t *testing.T) {
	generated, chart, err := Load(repoRoot(t))
	if err != nil {
		t.Fatalf("load cluster roles: %v", err)
	}

	rendered, err := Render(generated, chart)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if string(rendered) != string(chart) {
		t.Fatalf("%s differs from the rendered output; run `make sync-helm-rbac`", ChartRolePath)
	}

	again, err := Render(generated, rendered)
	if err != nil {
		t.Fatalf("render second pass: %v", err)
	}
	if string(again) != string(rendered) {
		t.Fatal("Render is not idempotent: a second pass changed the output")
	}
}

// TestRenderPreservesChartTemplating pins the requirement that the generator
// rewrites only the rules block, leaving the chart's Helm directives for
// metadata.name and labels intact.
func TestRenderPreservesChartTemplating(t *testing.T) {
	generated := []byte(`apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: manager-role
rules:
- apiGroups:
  - ""
  resources:
  - persistentvolumeclaims
  - pods
  verbs:
  - get
  - list
  - watch
`)
	chart := []byte(`apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: {{ include "langfuse-operator.fullname" . }}-manager
  labels:
    {{- include "langfuse-operator.labels" . | nindent 4 }}
rules:
  - apiGroups:
      - ""
    resources:
      - persistentvolumeclaims
    verbs:
      - get
      - list
      - watch
`)

	rendered, err := Render(generated, chart)
	if err != nil {
		t.Fatalf("render: %v", err)
	}

	for _, directive := range []string{
		`name: {{ include "langfuse-operator.fullname" . }}-manager`,
		`{{- include "langfuse-operator.labels" . | nindent 4 }}`,
	} {
		if !strings.Contains(string(rendered), directive) {
			t.Errorf("rendered chart dropped Helm directive %q", directive)
		}
	}

	rules, err := ParseRules(rendered)
	if err != nil {
		t.Fatalf("parse rendered rules: %v", err)
	}
	missing := Missing(Permissions(mustParse(t, generated)), Permissions(rules))
	if len(missing) > 0 {
		t.Errorf("rendered chart is missing %v", missing)
	}
}

// TestMissingDetectsDroppedResource covers the exact shape of the 0.10.0 bug:
// two rules that agree on verbs but where the chart lost one resource.
func TestMissingDetectsDroppedResource(t *testing.T) {
	want := Permissions(mustParse(t, []byte(`rules:
- apiGroups:
  - ""
  resources:
  - persistentvolumeclaims
  - pods
  verbs:
  - get
  - list
  - watch
`)))
	got := Permissions(mustParse(t, []byte(`rules:
  - apiGroups:
      - ""
    resources:
      - persistentvolumeclaims
    verbs:
      - get
      - list
      - watch
`)))

	missing := Missing(want, got)
	if len(missing) != 3 {
		t.Fatalf("expected 3 missing permissions, got %d: %v", len(missing), missing)
	}
	for _, perm := range missing {
		if perm.Resource != "pods" || perm.APIGroup != "" {
			t.Errorf("unexpected missing permission %v", perm)
		}
	}
	if got := missing[0].String(); got != "get core/pods" {
		t.Errorf("Permission.String() = %q, want %q", got, "get core/pods")
	}
}

func TestParseRulesRejectsDocumentWithoutRules(t *testing.T) {
	if _, err := ParseRules([]byte("kind: ClusterRole\n")); err == nil {
		t.Fatal("expected an error for a document with no rules block")
	}
}

func mustParse(t *testing.T, data []byte) []rbacv1.PolicyRule {
	t.Helper()
	rules, err := ParseRules(data)
	if err != nil {
		t.Fatalf("parse rules: %v", err)
	}
	return rules
}
