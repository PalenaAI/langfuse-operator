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

// Package rbacsync keeps the Helm chart's ClusterRole rules in sync with the
// controller-gen output in config/rbac/role.yaml.
//
// The chart template is what actually ships to users, but it is a hand-written
// file that controller-gen does not know about, so it can silently drift from
// the markers in the controllers. This package provides the splice used by
// `make sync-helm-rbac` and the parser used by the drift guard test.
package rbacsync

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
	rbacv1 "k8s.io/api/rbac/v1"
	sigsyaml "sigs.k8s.io/yaml"
)

// Paths of the two ClusterRole copies, relative to the repository root.
const (
	// GeneratedRolePath is the controller-gen output, the source of truth.
	GeneratedRolePath = "config/rbac/role.yaml"
	// ChartRolePath is the hand-maintained template that ships to users.
	ChartRolePath = "deploy/charts/langfuse-operator/templates/clusterrole.yaml"
)

// chartIndentSpaces is the indentation width the chart template uses. yaml.v3
// at this width reproduces the template's existing style exactly, so a sync
// that changes no permissions produces no diff.
const chartIndentSpaces = 2

// ErrNoRules reports a ClusterRole document without a top-level `rules:` key.
var ErrNoRules = errors.New("no top-level \"rules:\" key found")

// SplitAtRules divides a ClusterRole document into everything preceding the
// top-level `rules:` line and the rules block that follows it. The `rules:`
// line itself belongs to neither half, since Render re-emits it.
//
// Splitting textually rather than by unmarshalling lets this work on the Helm
// template, whose metadata contains `{{ ... }}` directives that are not valid
// YAML. Only the rules block has to be plain YAML, and it always is.
func SplitAtRules(data []byte) (head, rules string, err error) {
	lines := strings.Split(string(data), "\n")
	for i, line := range lines {
		if strings.TrimRight(line, " \t") != "rules:" {
			continue
		}
		head = strings.Join(lines[:i], "\n") + "\n"
		rules = strings.Join(lines[i+1:], "\n")
		return head, rules, nil
	}
	return "", "", ErrNoRules
}

// ParseRules extracts the policy rules from a ClusterRole document, tolerating
// Helm template directives anywhere before the `rules:` line.
func ParseRules(data []byte) ([]rbacv1.PolicyRule, error) {
	_, block, err := SplitAtRules(data)
	if err != nil {
		return nil, err
	}
	// The block keeps its original indentation; re-attaching it to a bare
	// `rules:` key parses identically whether it came from the generated role
	// (no extra indent) or the chart template (two spaces).
	var doc struct {
		Rules []rbacv1.PolicyRule `json:"rules"`
	}
	if err := sigsyaml.Unmarshal([]byte("rules:\n"+block), &doc); err != nil {
		return nil, fmt.Errorf("parse rules block: %w", err)
	}
	if len(doc.Rules) == 0 {
		return nil, fmt.Errorf("%w: rules block is empty", ErrNoRules)
	}
	return doc.Rules, nil
}

// Render returns the chart template contents that carry the generated role's
// rules, preserving the template's own head (its `metadata.name` and `labels`
// Helm directives) and re-emitting the generated rules in the chart's YAML
// style. Only the rules block is touched.
func Render(generated, chart []byte) ([]byte, error) {
	_, genRules, err := SplitAtRules(generated)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", GeneratedRolePath, err)
	}
	chartHead, _, err := SplitAtRules(chart)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", ChartRolePath, err)
	}

	// Re-emit through yaml.v3 rather than re-indenting text: controller-gen
	// writes sequences flush with their parent key, the chart indents them.
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte("rules:\n"+genRules), &doc); err != nil {
		return nil, fmt.Errorf("parse %s rules: %w", GeneratedRolePath, err)
	}
	if len(doc.Content) == 0 {
		return nil, fmt.Errorf("%s: %w", GeneratedRolePath, ErrNoRules)
	}

	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(chartIndentSpaces)
	if err := enc.Encode(doc.Content[0]); err != nil {
		return nil, fmt.Errorf("encode rules: %w", err)
	}
	if err := enc.Close(); err != nil {
		return nil, fmt.Errorf("encode rules: %w", err)
	}

	return append([]byte(chartHead), buf.Bytes()...), nil
}

// Load reads both ClusterRole copies from a repository root.
func Load(root string) (generated, chart []byte, err error) {
	genPath := filepath.Join(root, GeneratedRolePath)
	chartPath := filepath.Join(root, ChartRolePath)

	generated, err = os.ReadFile(genPath)
	if err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", genPath, err)
	}
	chart, err = os.ReadFile(chartPath)
	if err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", chartPath, err)
	}
	return generated, chart, nil
}

// Sync rewrites the chart template's rules block from the generated role. It
// reports whether the file changed, so callers can stay idempotent.
func Sync(root string) (changed bool, err error) {
	generated, chart, err := Load(root)
	if err != nil {
		return false, err
	}

	rendered, err := Render(generated, chart)
	if err != nil {
		return false, err
	}
	if string(rendered) == string(chart) {
		return false, nil
	}
	chartPath := filepath.Join(root, ChartRolePath)
	if err := os.WriteFile(chartPath, rendered, 0o644); err != nil {
		return false, fmt.Errorf("write %s: %w", chartPath, err)
	}
	return true, nil
}

// Permission is a single (apiGroup, resource, verb) triple, the granularity at
// which the Kubernetes authorizer actually decides.
type Permission struct {
	APIGroup string
	Resource string
	Verb     string
}

// String renders a permission the way an RBAC denial message reads.
func (p Permission) String() string {
	group := p.APIGroup
	if group == "" {
		group = "core"
	}
	return fmt.Sprintf("%s %s/%s", p.Verb, group, p.Resource)
}

// Permissions flattens policy rules into the set of triples they grant.
func Permissions(rules []rbacv1.PolicyRule) map[Permission]struct{} {
	perms := make(map[Permission]struct{})
	for _, rule := range rules {
		for _, group := range rule.APIGroups {
			for _, resource := range rule.Resources {
				for _, verb := range rule.Verbs {
					perms[Permission{APIGroup: group, Resource: resource, Verb: verb}] = struct{}{}
				}
			}
		}
	}
	return perms
}

// Missing returns the permissions granted by want but not by got, sorted for a
// stable diff. An empty result means got is a superset of want.
func Missing(want, got map[Permission]struct{}) []Permission {
	var missing []Permission
	for perm := range want {
		if _, ok := got[perm]; !ok {
			missing = append(missing, perm)
		}
	}
	sort.Slice(missing, func(i, j int) bool {
		return missing[i].String() < missing[j].String()
	})
	return missing
}
