package server

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

// TestWorkflowHygiene enforces high-signal, zero-friction security invariants
// across every GitHub Actions workflow in .github/workflows/:
//
//  1. Explicit top-level permissions with read-only/none scopes (elevated write
//     or id-token permissions belong on the individual job that needs them).
//  2. No pull_request_target triggers.
//  3. No direct ${{ github.event.* }}, ${{ inputs.* }}, or ${{ github.head_ref }}
//     interpolation inside run: scripts (pass them via step env: instead).
func TestWorkflowHygiene(t *testing.T) {
	dir := filepath.Join("..", "..", ".github", "workflows")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read workflows dir %s: %v", dir, err)
	}

	var files []string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		ext := strings.ToLower(filepath.Ext(entry.Name()))
		if ext == ".yml" || ext == ".yaml" {
			files = append(files, filepath.Join(dir, entry.Name()))
		}
	}
	sort.Strings(files)
	if len(files) == 0 {
		t.Fatalf("no workflow files found in %s", dir)
	}

	var violations []string
	for _, path := range files {
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			t.Fatalf("read %s: %v", path, readErr)
		}
		rel := filepath.Join(".github", "workflows", filepath.Base(path))
		violations = append(violations, checkWorkflowHygiene(rel, data)...)
	}

	if len(violations) > 0 {
		t.Errorf("workflow hygiene violations:\n  %s", strings.Join(violations, "\n  "))
	}
}

func checkWorkflowHygiene(filename string, data []byte) []string {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return []string{fmt.Sprintf("%s: invalid YAML: %v", filename, err)}
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 {
		return []string{fmt.Sprintf("%s: empty YAML document", filename)}
	}
	root := resolveYAMLAlias(doc.Content[0])
	if root.Kind != yaml.MappingNode {
		return []string{fmt.Sprintf("%s: expected top-level mapping, got kind %d", filename, root.Kind)}
	}

	var violations []string
	violations = append(violations, checkTopLevelPermissions(filename, root)...)
	violations = append(violations, checkNoPullRequestTarget(filename, root)...)
	violations = append(violations, checkNoUnsafeRunInterpolation(filename, root)...)
	return violations
}

func checkTopLevelPermissions(filename string, root *yaml.Node) []string {
	permsNode := yamlMapValue(root, "permissions")
	if permsNode == nil {
		return []string{fmt.Sprintf("%s: missing top-level permissions (declare read-only/none at top level and grant write/id-token scopes per job)", filename)}
	}
	permsNode = resolveYAMLAlias(permsNode)

	switch permsNode.Kind {
	case yaml.ScalarNode:
		if permsNode.Tag == "!!str" && permsNode.Value == "read-all" {
			return nil
		}
		return []string{fmt.Sprintf("%s:%d: top-level permissions %q must be a read-only/none mapping, {}, or \"read-all\"", filename, permsNode.Line, permsNode.Value)}
	case yaml.MappingNode:
		var violations []string
		for i := 0; i+1 < len(permsNode.Content); i += 2 {
			k := permsNode.Content[i]
			v := resolveYAMLAlias(permsNode.Content[i+1])
			if v.Kind != yaml.ScalarNode || v.Tag != "!!str" || (v.Value != "read" && v.Value != "none") {
				violations = append(violations, fmt.Sprintf("%s:%d: top-level permission %q is %q; only \"read\" or \"none\" allowed at top level (move elevated scopes to job-level permissions)", filename, v.Line, k.Value, v.Value))
			}
		}
		return violations
	default:
		return []string{fmt.Sprintf("%s:%d: top-level permissions must be a mapping or \"read-all\"", filename, permsNode.Line)}
	}
}

func checkNoPullRequestTarget(filename string, root *yaml.Node) []string {
	onNode := yamlMapValue(root, "on")
	if onNode == nil {
		return nil
	}
	onNode = resolveYAMLAlias(onNode)

	switch onNode.Kind {
	case yaml.ScalarNode:
		if onNode.Value == "pull_request_target" {
			return []string{fmt.Sprintf("%s:%d: workflow must not trigger on pull_request_target", filename, onNode.Line)}
		}
	case yaml.SequenceNode:
		var violations []string
		for _, elem := range onNode.Content {
			elem = resolveYAMLAlias(elem)
			if elem.Kind == yaml.ScalarNode && elem.Value == "pull_request_target" {
				violations = append(violations, fmt.Sprintf("%s:%d: workflow must not trigger on pull_request_target", filename, elem.Line))
			}
		}
		return violations
	case yaml.MappingNode:
		var violations []string
		for i := 0; i+1 < len(onNode.Content); i += 2 {
			k := onNode.Content[i]
			if k.Value == "pull_request_target" {
				violations = append(violations, fmt.Sprintf("%s:%d: workflow must not trigger on pull_request_target", filename, k.Line))
			}
		}
		return violations
	}
	return nil
}

func checkNoUnsafeRunInterpolation(filename string, root *yaml.Node) []string {
	jobsNode := yamlMapValue(root, "jobs")
	if jobsNode == nil {
		return nil
	}
	jobsNode = resolveYAMLAlias(jobsNode)
	if jobsNode.Kind != yaml.MappingNode {
		return nil
	}

	var violations []string
	for i := 0; i+1 < len(jobsNode.Content); i += 2 {
		jobName := jobsNode.Content[i].Value
		jobNode := resolveYAMLAlias(jobsNode.Content[i+1])
		if jobNode.Kind != yaml.MappingNode {
			continue
		}
		stepsNode := yamlMapValue(jobNode, "steps")
		if stepsNode == nil {
			continue
		}
		stepsNode = resolveYAMLAlias(stepsNode)
		if stepsNode.Kind != yaml.SequenceNode {
			continue
		}
		for idx, stepNode := range stepsNode.Content {
			stepNode = resolveYAMLAlias(stepNode)
			if stepNode.Kind != yaml.MappingNode {
				continue
			}
			runNode := yamlMapValue(stepNode, "run")
			if runNode == nil {
				continue
			}
			runNode = resolveYAMLAlias(runNode)
			if runNode.Kind != yaml.ScalarNode {
				continue
			}
			stepLabel := fmt.Sprintf("#%d", idx+1)
			if nameNode := yamlMapValue(stepNode, "name"); nameNode != nil && nameNode.Kind == yaml.ScalarNode && nameNode.Value != "" {
				stepLabel = fmt.Sprintf("%q", nameNode.Value)
			}
			for _, expr := range extractGHExpressions(runNode.Value) {
				for _, ctx := range findUnsafeContextsInExpr(expr) {
					violations = append(violations, fmt.Sprintf(
						"%s:%d: job %q step %s interpolates %q in run:; pass it through step env: instead",
						filename, runNode.Line, jobName, stepLabel, ctx,
					))
				}
			}
		}
	}
	return violations
}

// extractGHExpressions returns the interior of every ${{ ... }} expression in s.
// It tracks GitHub Actions single-quoted string literals (with doubled
// single-quote escapes) so a "}}" inside a string literal does not prematurely
// terminate the expression.
func extractGHExpressions(s string) []string {
	var out []string
	for i := 0; i < len(s); {
		rel := strings.Index(s[i:], "${{")
		if rel < 0 {
			break
		}
		start := i + rel + 3
		j := start
		inStr := false
		closed := false
		for j < len(s) {
			if inStr {
				if s[j] == '\'' {
					if j+1 < len(s) && s[j+1] == '\'' {
						j += 2
						continue
					}
					inStr = false
				}
				j++
				continue
			}
			if s[j] == '\'' {
				inStr = true
				j++
				continue
			}
			if j+1 < len(s) && s[j] == '}' && s[j+1] == '}' {
				out = append(out, s[start:j])
				i = j + 2
				closed = true
				break
			}
			j++
		}
		if !closed {
			break
		}
	}
	return out
}

type ghTokenKind int

const (
	tokIdent ghTokenKind = iota
	tokDot
	tokLBracket
	tokRBracket
	tokString
	tokOther
)

type ghToken struct {
	kind ghTokenKind
	val  string
}

// tokenizeGHExpr lexes a GitHub Actions expression into identifiers, dots,
// brackets, single-quoted strings, and other punctuation, discarding whitespace.
// GitHub Actions allows arbitrary Unicode whitespace between tokens and uses
// single quotes (with doubled single-quote escaping) for string literals.
func tokenizeGHExpr(expr string) []ghToken {
	var toks []ghToken
	for i := 0; i < len(expr); {
		r, size := utf8.DecodeRuneInString(expr[i:])
		if unicode.IsSpace(r) {
			i += size
			continue
		}
		c := expr[i]
		switch {
		case c == '.':
			toks = append(toks, ghToken{kind: tokDot, val: "."})
			i++
		case c == '[':
			toks = append(toks, ghToken{kind: tokLBracket, val: "["})
			i++
		case c == ']':
			toks = append(toks, ghToken{kind: tokRBracket, val: "]"})
			i++
		case c == '\'':
			var b strings.Builder
			i++
			for i < len(expr) {
				if expr[i] == '\'' {
					if i+1 < len(expr) && expr[i+1] == '\'' {
						b.WriteByte('\'')
						i += 2
						continue
					}
					i++
					break
				}
				b.WriteByte(expr[i])
				i++
			}
			toks = append(toks, ghToken{kind: tokString, val: b.String()})
		case isIdentStart(c):
			start := i
			i++
			for i < len(expr) && isIdentPart(expr[i]) {
				i++
			}
			toks = append(toks, ghToken{kind: tokIdent, val: expr[start:i]})
		default:
			toks = append(toks, ghToken{kind: tokOther, val: expr[i : i+1]})
			i++
		}
	}
	return toks
}

func isIdentStart(c byte) bool {
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_'
}

func isIdentPart(c byte) bool {
	return isIdentStart(c) || (c >= '0' && c <= '9') || c == '-'
}

// findUnsafeContextsInExpr finds references to github.event (and its
// sub-properties), github.head_ref, inputs (and its sub-properties), or broad
// github context accesses (bare github, github.*, or computed github[...])
// inside a parsed GitHub Actions expression.
func findUnsafeContextsInExpr(expr string) []string {
	toks := tokenizeGHExpr(expr)
	var found []string

	for i := 0; i < len(toks); i++ {
		if toks[i].kind != tokIdent {
			continue
		}
		// Skip property names after '.' (e.g. foo.inputs or steps.x.inputs).
		if i > 0 && toks[i-1].kind == tokDot {
			continue
		}

		switch strings.ToLower(toks[i].val) {
		case "inputs":
			label, end := consumePropertyChain(toks, i, toks[i].val)
			found = append(found, label)
			i = end

		case "github":
			if i+2 < len(toks) && toks[i+1].kind == tokDot {
				if toks[i+2].kind == tokIdent {
					prop := strings.ToLower(toks[i+2].val)
					if prop == "event" || prop == "head_ref" {
						label, end := consumePropertyChain(toks, i+2, toks[i].val+"."+toks[i+2].val)
						found = append(found, label)
						i = end
					}
				} else if toks[i+2].val == "*" {
					found = append(found, toks[i].val+".*")
					i += 2
				}
				continue
			}
			if i+1 < len(toks) && toks[i+1].kind == tokLBracket {
				if i+3 < len(toks) && toks[i+2].kind == tokString && toks[i+3].kind == tokRBracket {
					prop := strings.ToLower(toks[i+2].val)
					if prop == "event" || prop == "head_ref" {
						prefix := fmt.Sprintf("%s['%s']", toks[i].val, toks[i+2].val)
						label, end := consumePropertyChain(toks, i+3, prefix)
						found = append(found, label)
						i = end
					}
					continue
				}
				// Computed lookup (e.g. github[env.KEY]) can resolve to event or head_ref.
				found = append(found, toks[i].val+"[...]")
				continue
			}
			// Bare `github` (e.g. toJSON(github)) exposes github.event and github.head_ref.
			if i+1 >= len(toks) || (toks[i+1].kind != tokDot && toks[i+1].kind != tokLBracket) {
				found = append(found, toks[i].val)
			}
		}
	}

	return found
}

// consumePropertyChain appends any immediately following .ident or ['key']
// dereferences to prefix and returns the formatted label and last consumed index.
func consumePropertyChain(toks []ghToken, idx int, prefix string) (string, int) {
	var b strings.Builder
	b.WriteString(prefix)
	for {
		if idx+2 < len(toks) && toks[idx+1].kind == tokDot && toks[idx+2].kind == tokIdent {
			b.WriteByte('.')
			b.WriteString(toks[idx+2].val)
			idx += 2
			continue
		}
		if idx+3 < len(toks) && toks[idx+1].kind == tokLBracket && toks[idx+2].kind == tokString && toks[idx+3].kind == tokRBracket {
			b.WriteString("['")
			b.WriteString(toks[idx+2].val)
			b.WriteString("']")
			idx += 3
			continue
		}
		break
	}
	return b.String(), idx
}

func yamlMapValue(m *yaml.Node, key string) *yaml.Node {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

func resolveYAMLAlias(n *yaml.Node) *yaml.Node {
	for n != nil && n.Kind == yaml.AliasNode && n.Alias != nil {
		n = n.Alias
	}
	return n
}

func TestWorkflowHygieneChecks(t *testing.T) {
	tests := []struct {
		name      string
		yaml      string
		wantSub   []string
		wantClean bool
	}{
		{
			name: "valid read-only top-level with job-level write and env indirection",
			yaml: `
name: Release
on:
  workflow_dispatch:
    inputs:
      version:
        required: true
permissions:
  contents: read
jobs:
  build:
    runs-on: ubuntu-latest
    permissions:
      contents: read
      packages: write
    defaults:
      run:
        working-directory: pkg
    steps:
      - name: Safe step
        env:
          INPUT_VERSION: ${{ github.event.inputs.version }}
          INPUT_TAG: ${{ inputs.version }}
        run: |
          echo "$INPUT_VERSION"
          echo "${{ github.event_name }}"
          echo "${{ github.ref_name }}"
          echo "${{ github['sha'] }}"
          echo "${{ env.DOCKER_REPO }}"
          echo "${{ steps.foo.outputs.bar }}"
          echo "${{ needs.prev.outputs.version }}"
          echo "${{ contains('inputs.tag', 'tag') }}"
          echo "${{ contains('github.event.pull_request.title', 'title') }}"
          echo "${{ steps.foo.inputs }}"
`,
			wantClean: true,
		},
		{
			name: "valid empty top-level permissions map",
			yaml: `
name: Empty perms
on: push
permissions: {}
jobs:
  test:
    runs-on: ubuntu-latest
    steps:
      - run: echo ok
`,
			wantClean: true,
		},
		{
			name: "valid read-all top-level permissions",
			yaml: `
name: Read all
on: [push, pull_request]
permissions: read-all
jobs:
  test:
    runs-on: ubuntu-latest
    steps:
      - run: echo ok
`,
			wantClean: true,
		},
		{
			name: "valid none permission in map",
			yaml: `
name: Explicit none
on: push
permissions:
  contents: read
  issues: none
jobs:
  test:
    runs-on: ubuntu-latest
    steps:
      - run: echo ok
`,
			wantClean: true,
		},
		{
			name: "reject missing top-level permissions",
			yaml: `
name: Missing perms
on: push
jobs:
  test:
    runs-on: ubuntu-latest
    steps:
      - run: echo ok
`,
			wantSub: []string{"missing top-level permissions"},
		},
		{
			name: "reject top-level write permission",
			yaml: `
name: Write perms
on: push
permissions:
  contents: read
  packages: write
jobs:
  test:
    runs-on: ubuntu-latest
    steps:
      - run: echo ok
`,
			wantSub: []string{`top-level permission "packages" is "write"`},
		},
		{
			name: "reject top-level write-all",
			yaml: `
name: Write all
on: push
permissions: write-all
jobs:
  test:
    runs-on: ubuntu-latest
    steps:
      - run: echo ok
`,
			wantSub: []string{`top-level permissions "write-all"`},
		},
		{
			name: "reject null top-level permissions",
			yaml: `
name: Null perms
on: push
permissions:
jobs:
  test:
    runs-on: ubuntu-latest
    steps:
      - run: echo ok
`,
			wantSub: []string{`top-level permissions ""`},
		},
		{
			name: "reject pull_request_target as mapping",
			yaml: `
name: PRT map
on:
  pull_request_target:
    types: [opened]
permissions:
  contents: read
jobs:
  test:
    runs-on: ubuntu-latest
    steps:
      - run: echo ok
`,
			wantSub: []string{"must not trigger on pull_request_target"},
		},
		{
			name: "reject pull_request_target as sequence",
			yaml: `
name: PRT list
on: [push, pull_request_target]
permissions:
  contents: read
jobs:
  test:
    runs-on: ubuntu-latest
    steps:
      - run: echo ok
`,
			wantSub: []string{"must not trigger on pull_request_target"},
		},
		{
			name: "reject pull_request_target as scalar",
			yaml: `
name: PRT scalar
on: pull_request_target
permissions:
  contents: read
jobs:
  test:
    runs-on: ubuntu-latest
    steps:
      - run: echo ok
`,
			wantSub: []string{"must not trigger on pull_request_target"},
		},
		{
			name: "reject github.event.* in run",
			yaml: `
name: Unsafe event input
on: workflow_dispatch
permissions:
  contents: read
jobs:
  build:
    runs-on: ubuntu-latest
    steps:
      - name: Tag version
        run: git tag "v${{ github.event.inputs.version }}"
`,
			wantSub: []string{`job "build" step "Tag version" interpolates "github.event.inputs.version" in run:`},
		},
		{
			name: "reject bare github.event, inputs, and github in run expression",
			yaml: `
name: Unsafe bare contexts
on: pull_request
permissions:
  contents: read
jobs:
  build:
    runs-on: ubuntu-latest
    steps:
      - run: |
          echo '${{ toJSON(github.event) }}'
          echo '${{ toJSON(inputs) }}'
          echo '${{ toJSON(github) }}'
`,
			wantSub: []string{
				`job "build" step #1 interpolates "github.event" in run:`,
				`job "build" step #1 interpolates "inputs" in run:`,
				`job "build" step #1 interpolates "github" in run:`,
			},
		},
		{
			name: "reject inputs.* in run",
			yaml: `
name: Unsafe inputs
on: workflow_dispatch
permissions:
  contents: read
jobs:
  build:
    runs-on: ubuntu-latest
    steps:
      - name: Push tag
        run: echo "${{ inputs.tag }}"
`,
			wantSub: []string{`job "build" step "Push tag" interpolates "inputs.tag" in run:`},
		},
		{
			name: "reject github.head_ref in run",
			yaml: `
name: Unsafe head_ref
on: pull_request
permissions:
  contents: read
jobs:
  build:
    runs-on: ubuntu-latest
    steps:
      - name: Print branch
        run: echo "${{ github.head_ref }}"
`,
			wantSub: []string{`job "build" step "Print branch" interpolates "github.head_ref" in run:`},
		},
		{
			name: "reject whitespace-separated tokens and string literals containing }}",
			yaml: `
name: Lexer edge cases
on: pull_request
permissions:
  contents: read
jobs:
  build:
    runs-on: ubuntu-latest
    steps:
      - name: Tricky
        run: |
          echo "${{ inputs . tag }}"
          echo "${{ github . event . pull_request . title }}"
          echo "${{ 'foo}}bar' && inputs.branch }}"
          echo "${{ 'it''s }}' && github . head_ref }}"
          echo "${{ GITHUB [ 'head_ref' ] }}"
          echo "${{ Inputs['tag'] }}"
          echo "${{ github['event'].pull_request.title }}"
          echo "${{ github .` + "\u00a0" + `event.action }}"
          echo "${{ github[env.KEY].action }}"
          echo "${{ github.* }}"
`,
			wantSub: []string{
				`interpolates "inputs.tag" in run:`,
				`interpolates "github.event.pull_request.title" in run:`,
				`interpolates "inputs.branch" in run:`,
				`interpolates "github.head_ref" in run:`,
				`interpolates "GITHUB['head_ref']" in run:`,
				`interpolates "Inputs['tag']" in run:`,
				`interpolates "github['event'].pull_request.title" in run:`,
				`interpolates "github.event.action" in run:`,
				`interpolates "github[...]" in run:`,
				`interpolates "github.*" in run:`,
			},
		},
		{
			name:    "reject invalid YAML",
			yaml:    "name: [unclosed\n",
			wantSub: []string{"invalid YAML"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := checkWorkflowHygiene("test.yml", []byte(tc.yaml))
			if tc.wantClean {
				if len(got) > 0 {
					t.Fatalf("expected no violations, got:\n  %s", strings.Join(got, "\n  "))
				}
				return
			}
			joined := strings.Join(got, "\n")
			for _, sub := range tc.wantSub {
				if !strings.Contains(joined, sub) {
					t.Errorf("expected violation containing %q, got:\n%s", sub, joined)
				}
			}
		})
	}
}
