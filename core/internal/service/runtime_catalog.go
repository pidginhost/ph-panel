package service

import (
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

// PHPRuntimeName is the runtime family that supports per-domain
// version overrides (MultiPHP).
const PHPRuntimeName = "php"

// DefaultRuntimeChoices mirrors the built-in runtime definitions
// embedded in the agent. The admin runtime table extends this set;
// it does not have to duplicate every built-in row before tenants can
// keep using the default stacks.
var DefaultRuntimeChoices = map[string][]string{
	"php":    {"8.3", "8.4", "8.5"},
	"python": {"3.12", "3.13", "3.14"},
	"node":   {"22"},
	"static": {"1"},
}

// RuntimeChoicesFromCatalog merges the agent built-ins with the
// panel-managed runtime catalog. The output is stable for API
// responses and SPA selects.
func RuntimeChoicesFromCatalog(rows []models.Runtime) map[string][]string {
	out := make(map[string][]string, len(DefaultRuntimeChoices)+len(rows))
	for name, versions := range DefaultRuntimeChoices {
		out[name] = append([]string(nil), versions...)
	}
	for _, rt := range rows {
		name := strings.TrimSpace(rt.Name)
		version := strings.TrimSpace(rt.Version)
		if name == "" || version == "" {
			continue
		}
		if !containsString(out[name], version) {
			out[name] = append(out[name], version)
		}
	}
	for name := range out {
		sort.SliceStable(out[name], func(i, j int) bool {
			return runtimeVersionLess(out[name][i], out[name][j])
		})
	}
	return out
}

// RuntimeChoicesForLabels returns the built-ins plus catalog rows
// available to a node with the supplied labels. Fleet-wide rows have
// an empty scope and are always included.
func RuntimeChoicesForLabels(rows []models.Runtime, labels []string) map[string][]string {
	available := make([]models.Runtime, 0, len(rows))
	for _, rt := range rows {
		if len(rt.Scope) == 0 || ScopeMatchesLabels(rt.Scope, labels) {
			available = append(available, rt)
		}
	}
	return RuntimeChoicesFromCatalog(available)
}

// runtimeCapabilityPrefix starts every runtime token a node's heartbeat
// carries.
const runtimeCapabilityPrefix = "runtime-"

// RuntimeCapability is the heartbeat token a node reports for an installed
// runtime version. Wire contract with the agent (cmd/agent
// runtimeCapability): both sides must build the same token.
func RuntimeCapability(name, version string) string {
	return runtimeCapabilityPrefix + strings.ToLower(strings.TrimSpace(name)) + "-" +
		strings.ReplaceAll(strings.TrimSpace(version), ".", "_")
}

// RuntimeInstalledOnNode reports whether a node whose last heartbeat carried
// capabilities can launch the runtime version. A node that reported no
// runtime token at all is not gated: an agent too old to probe and a node
// without a heartbeat both send none. Once a node reports runtimes, only an
// exact reported token is evidence that a version is installed.
func RuntimeInstalledOnNode(capabilities []string, name, version string) bool {
	if !slices.ContainsFunc(capabilities, func(c string) bool {
		return strings.HasPrefix(c, runtimeCapabilityPrefix)
	}) {
		return true
	}
	return slices.Contains(capabilities, RuntimeCapability(name, version))
}

// RuntimeChoicesInstalledOnNode keeps the choices RuntimeInstalledOnNode
// accepts. A runtime left without versions is dropped.
func RuntimeChoicesInstalledOnNode(choices map[string][]string, capabilities []string) map[string][]string {
	out := make(map[string][]string, len(choices))
	for name, versions := range choices {
		for _, version := range versions {
			if RuntimeInstalledOnNode(capabilities, name, version) {
				out[name] = append(out[name], version)
			}
		}
	}
	return out
}

func RuntimeChoiceValid(choices map[string][]string, name, version string) bool {
	return containsString(choices[strings.TrimSpace(name)], strings.TrimSpace(version))
}

// RuntimesWithBuiltins returns the admin-facing runtime list: the
// panel-managed catalog rows followed by a synthesized, read-only entry
// for every built-in (name, version) the agent ships that the catalog has
// not already defined. Built-in entries carry BuiltIn=true and a zero ID
// so the admin SPA renders them without edit/delete actions.
//
// This keeps the admin runtime view consistent with the account view
// (RuntimeChoicesFromCatalog already merges the built-ins) WITHOUT seeding
// the catalog table: the catalog "extends" the built-ins, it does not
// duplicate them, so nothing here is persisted or pushed to agents.
func RuntimesWithBuiltins(catalog []models.Runtime) []models.Runtime {
	// Index the operator catalog so we never synthesize a built-in entry
	// for a (name, version) the operator has already defined explicitly.
	have := make(map[string]map[string]struct{}, len(catalog))
	for _, rt := range catalog {
		name := strings.TrimSpace(rt.Name)
		if have[name] == nil {
			have[name] = make(map[string]struct{})
		}
		have[name][strings.TrimSpace(rt.Version)] = struct{}{}
	}

	out := make([]models.Runtime, 0, len(catalog)+len(DefaultRuntimeChoices))
	out = append(out, catalog...)

	names := make([]string, 0, len(DefaultRuntimeChoices))
	for name := range DefaultRuntimeChoices {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		versions := append([]string(nil), DefaultRuntimeChoices[name]...)
		sort.SliceStable(versions, func(i, j int) bool {
			return runtimeVersionLess(versions[i], versions[j])
		})
		for _, v := range versions {
			if _, ok := have[name][v]; ok {
				continue // operator catalog already defines this tuple
			}
			out = append(out, models.Runtime{Name: name, Version: v, BuiltIn: true})
		}
	}
	return out
}

// ScopeMatchesLabels implements runtime scope routing: empty scope
// is fleet-wide, otherwise at least one node label must intersect.
func ScopeMatchesLabels(scope, labels []string) bool {
	if len(scope) == 0 {
		return true
	}
	labelSet := make(map[string]struct{}, len(labels))
	for _, raw := range labels {
		labelSet[strings.ToLower(strings.TrimSpace(raw))] = struct{}{}
	}
	for _, raw := range scope {
		if _, ok := labelSet[strings.ToLower(strings.TrimSpace(raw))]; ok {
			return true
		}
	}
	return false
}

func containsString(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}

func runtimeVersionLess(a, b string) bool {
	ap := strings.Split(a, ".")
	bp := strings.Split(b, ".")
	for i := 0; i < len(ap) || i < len(bp); i++ {
		as, bs := "", ""
		if i < len(ap) {
			as = ap[i]
		}
		if i < len(bp) {
			bs = bp[i]
		}
		ai, aerr := strconv.Atoi(as)
		bi, berr := strconv.Atoi(bs)
		if aerr == nil && berr == nil {
			if ai != bi {
				return ai < bi
			}
			continue
		}
		if as != bs {
			return as < bs
		}
	}
	return false
}
