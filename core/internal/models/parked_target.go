package models

import (
	"regexp"
	"strings"

	"github.com/google/uuid"
)

var repeatedSlashes = regexp.MustCompile(`/{2,}`)

// SiteFolder is the folder a document root names, spelled so that two roots
// of one account compare equal when the node serves the same folder: blank
// is public_html, repeated and trailing slashes do not count, and a path
// inside the home is relative to it. It follows the migration that linked
// the parked domains that existed before targets were recorded, which trims
// spaces only.
func SiteFolder(homeDir, documentRoot string) string {
	root := strings.Trim(documentRoot, " ")
	if root == "" {
		return "public_html"
	}
	path := strings.TrimRight(repeatedSlashes.ReplaceAllString(root, "/"), "/")
	home := strings.TrimRight(strings.Trim(homeDir, " "), "/")
	if home != "" && strings.HasPrefix(path, home+"/") {
		return path[len(home)+1:]
	}
	return path
}

// ParkedTargets gives each live parked domain among domains, all of one
// account whose home is homeDir, the live main or addon domain that serves
// the same folder, when exactly one does. A parked domain without such a
// site is left out, whatever target it has now.
func ParkedTargets(homeDir string, domains []Domain) map[uuid.UUID]uuid.UUID {
	sites := map[string][]uuid.UUID{}
	for _, d := range domains {
		if d.Status != DomainStatusDeleted && (d.Type == DomainTypeMain || d.Type == DomainTypeAddon) {
			folder := SiteFolder(homeDir, d.DocumentRoot)
			sites[folder] = append(sites[folder], d.ID)
		}
	}
	targets := map[uuid.UUID]uuid.UUID{}
	for _, d := range domains {
		if d.Status == DomainStatusDeleted || d.Type != DomainTypeParked {
			continue
		}
		if ids := sites[SiteFolder(homeDir, d.DocumentRoot)]; len(ids) == 1 {
			targets[d.ID] = ids[0]
		}
	}
	return targets
}
