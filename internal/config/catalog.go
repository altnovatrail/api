package config

import (
	"fmt"
	"slices"
	"strings"
)

// VarCatalogModules is the deployment's list of modules: the IDs of the modules
// whose current version the catalog may give, separated by commas. Unset or
// empty, the catalog gives the whole pinned index. On novatrail, infra sets it.
const VarCatalogModules = "API_CATALOG_MODULES"

// VarNewProfileModules is the modules a new profile starts with: the IDs of the
// modules connected to it as it is made, each that suits its learner, separated
// by commas. Unset or empty, a new profile has none connected. On novatrail,
// infra sets it.
const VarNewProfileModules = "API_NEW_PROFILE_MODULES"

func init() {
	declared[VarCatalogModules] = struct{}{}
	declared[VarNewProfileModules] = struct{}{}
}

// Catalog is what api check reads of the deployment's lists of modules.
type Catalog struct {
	// Modules is each ID of the catalog's list, in its order, or nil when the
	// variable is unset or empty: the whole index.
	Modules []string
	// NewProfile is each ID of the list of a new profile's modules, in its order,
	// or nil when the variable is unset or empty: none.
	NewProfile []string
	// PackagesDir is the absolute path of the folder of the packages, whose
	// index the lists are checked against; empty with no list.
	PackagesDir string
	// PackagesLocal reads that folder by the pin it holds: VarPackagesLocal.
	PackagesLocal bool
}

// CatalogFrom reads the deployment's lists of modules from a set of KEY=VALUE
// strings, with the folder of the packages whose index the caller checks them
// against: whether the pinned index holds each ID is no matter of the
// variables. With no list the folder is neither read nor checked.
func CatalogFrom(environ []string) (Catalog, error) {
	env := read(environ)
	// The variable is refused where the process is deployed whatever the list,
	// so that the check before the migrations stops a deployment that sets it.
	local, err := packagesLocal(env)
	if err != nil {
		return Catalog{}, err
	}
	modules, newProfile, err := moduleLists(env)
	if err != nil || modules == nil && newProfile == nil {
		return Catalog{}, err
	}
	dir, err := packagesDir(env)
	if err != nil {
		return Catalog{}, err
	}
	return Catalog{Modules: modules, NewProfile: newProfile, PackagesDir: dir, PackagesLocal: local}, nil
}

// moduleLists is the catalog's list and the list of a new profile's modules. A
// module of the second that the first leaves out is refused: the catalog would
// not give it, so no profile would ever get it.
func moduleLists(env environment) (catalog, newProfile []string, err error) {
	if catalog, err = list(env, VarCatalogModules, "module IDs"); err != nil {
		return nil, nil, err
	}
	if newProfile, err = list(env, VarNewProfileModules, "module IDs"); err != nil {
		return nil, nil, err
	}
	for _, id := range newProfile {
		if catalog != nil && !slices.Contains(catalog, id) {
			return nil, nil, fmt.Errorf("%w: %s names %q, which %s leaves out", ErrInvalid, VarNewProfileModules, id, VarCatalogModules)
		}
	}
	return catalog, newProfile, nil
}

// list is the list of what — "module IDs" — the variable name holds in env, nil
// when it holds none. The list is refused when it has an empty entry or names
// one twice: each would be a typo, and a typo leaves an entry out without a word.
func list(env environment, name, what string) ([]string, error) {
	value, set := env[name]
	if !set {
		return nil, nil
	}
	entries := []string{}
	for entry := range strings.SplitSeq(value, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			return nil, fmt.Errorf("%w: %s must list %s separated by commas, got %q", ErrInvalid, name, what, value)
		}
		if slices.Contains(entries, entry) {
			return nil, fmt.Errorf("%w: %s names %q twice", ErrInvalid, name, entry)
		}
		entries = append(entries, entry)
	}
	return entries, nil
}
