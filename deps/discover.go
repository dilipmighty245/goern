package deps

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// MaxDiscoverFiles bounds the dependency files one Discover call reads.
const MaxDiscoverFiles = 2000

// skippedDirectories hold vendored code, build output or tool state, not the project's own manifests.
var skippedDirectories = map[string]bool{
	".git": true, ".hg": true, ".svn": true, ".idea": true, ".vscode": true, ".gradle": true, ".mvn": true,
	"node_modules": true, "venv": true, ".venv": true, "env": true, ".env": true, "__pycache__": true,
	".tox": true, ".nox": true, ".mypy_cache": true, ".pytest_cache": true, "site-packages": true,
	"build": true, "target": true, "dist": true, "out": true, "vendor": true, "testdata": true,
}

// Discovery is the result of reading every dependency file under a repository.
type Discovery struct {
	Inventory Inventory
	// Files lists the files that were read, relative to the root, in the order they were read.
	Files []string
}

// Discover reads the dependency files under root without running any build tool. In each directory the
// best source wins: a lock file, else pyproject.toml/setup.cfg/Pipfile, else a requirements file. A
// source that yields nothing falls through to the next one. Declared-only results and repositories
// with no dependency file at all produce warnings. A file that cannot be read becomes a warning, so
// one broken manifest does not hide the rest.
func Discover(root string) (Discovery, error) {
	info, err := os.Stat(root)
	if err != nil {
		return Discovery{}, err
	}
	if !info.IsDir() {
		return Discovery{}, fmt.Errorf("deps: %s is not a directory", root)
	}
	var found Discovery
	var parts []Inventory
	var warnings []string
	walkErr := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("%s: %v", relativeTo(root, path), err))
			if entry != nil && entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !entry.IsDir() {
			return nil
		}
		if path != root && (skippedDirectories[entry.Name()] || skippedDirectories[strings.ToLower(entry.Name())]) {
			return filepath.SkipDir
		}
		names, err := os.ReadDir(path)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("%s: %v", relativeTo(root, path), err))
			return nil
		}
		for _, chain := range chooseFiles(names) {
			for _, tierFiles := range chain.tiers {
				entries := 0
				for _, name := range tierFiles {
					if len(found.Files) >= MaxDiscoverFiles {
						warnings = append(warnings, fmt.Sprintf("stopped after %d dependency files; the rest were not read", MaxDiscoverFiles))
						return filepath.SkipAll
					}
					file := filepath.Join(path, name)
					display := relativeTo(root, file)
					inventory, err := ReadFile(file, "")
					if err != nil {
						warnings = append(warnings, fmt.Sprintf("%s: %v", display, err))
						continue
					}
					declaredOnly := true
					for index := range inventory.Entries {
						inventory.Entries[index].Source = relabel(inventory.Entries[index].Source, file, display)
						declaredOnly = declaredOnly && inventory.Entries[index].Evidence == Declared
					}
					for index := range inventory.Boms {
						inventory.Boms[index].Source = relabel(inventory.Boms[index].Source, file, display)
					}
					for index, warning := range inventory.Warnings {
						inventory.Warnings[index] = relabel(warning, file, display)
					}
					if len(inventory.Entries) == 0 {
						warnings = append(warnings, fmt.Sprintf("%s: no dependencies declared", display))
					} else if chain.ecosystem == "python" && declaredOnly {
						warnings = append(warnings, fmt.Sprintf("%s: no lock file for %s; only the declared dependencies are listed, "+
							"so transitive dependencies are missing (generate a lock file, for example with uv lock)",
							display, relativeTo(root, path)))
					}
					entries += len(inventory.Entries)
					found.Files = append(found.Files, display)
					parts = append(parts, inventory)
				}
				if entries > 0 {
					break
				}
			}
		}
		return nil
	})
	if walkErr != nil {
		return Discovery{}, walkErr
	}
	if len(found.Files) == 0 {
		warnings = append(warnings, "no lock file, pyproject.toml, requirements file, pom.xml or build.gradle found; "+
			"this may be a library or a sample program with no declared dependencies")
	}
	parts = append(parts, Inventory{Warnings: warnings})
	found.Inventory = Merge(parts...)
	return found, nil
}

func relabel(text, file, display string) string {
	return strings.ReplaceAll(text, file, display)
}

func relativeTo(root, path string) string {
	if relative, err := filepath.Rel(root, path); err == nil {
		return filepath.ToSlash(relative)
	}
	return path
}

// fileChain is the dependency files of one ecosystem in one directory, best source first. The reader
// takes the first tier that yields dependencies: a lock file holds the resolved graph, a manifest
// only what the project asked for, and a requirements file is the weakest evidence.
type fileChain struct {
	ecosystem string
	tiers     [][]string
}

func chooseFiles(entries []os.DirEntry) []fileChain {
	var locks, manifests, requirements, jvmLocks, jvmManifests []string
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			continue
		}
		name := entry.Name()
		lower := strings.ToLower(name)
		switch kind := detectPythonKind(lower); kind {
		case KindUVLock, KindPoetryLock, KindPDMLock, KindPylock, KindPipfileLock:
			locks = append(locks, name)
		case KindPyproject, KindSetupCfg, KindPipfile:
			manifests = append(manifests, name)
		case KindRequirements:
			requirements = append(requirements, name)
		default:
			switch {
			case strings.HasSuffix(lower, ".lockfile"):
				jvmLocks = append(jvmLocks, name)
			case lower == "pom.xml", lower == "build.gradle", lower == "build.gradle.kts":
				jvmManifests = append(jvmManifests, name)
			}
		}
	}
	var chains []fileChain
	for _, group := range []struct {
		ecosystem string
		tiers     [][]string
	}{{"python", [][]string{locks, manifests, requirements}}, {"jvm", [][]string{jvmLocks, jvmManifests}}} {
		var tiers [][]string
		for _, tier := range group.tiers {
			if len(tier) > 0 {
				slices.Sort(tier)
				tiers = append(tiers, tier)
			}
		}
		if len(tiers) > 0 {
			chains = append(chains, fileChain{ecosystem: group.ecosystem, tiers: tiers})
		}
	}
	return chains
}
