package deps

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func writeTree(tester *testing.T, files map[string]string) string {
	tester.Helper()
	root := tester.TempDir()
	for name, content := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			tester.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			tester.Fatal(err)
		}
	}
	return root
}

func python(tester *testing.T, inventory Inventory, name string) Entry {
	tester.Helper()
	found := inventory.Find("", name)
	if len(found) != 1 {
		tester.Fatalf("%s entries = %d, want 1: %+v", name, len(found), found)
	}
	if found[0].Ecosystem != "pypi" {
		tester.Fatalf("%s ecosystem = %q", name, found[0].Ecosystem)
	}
	return found[0]
}

func expect(tester *testing.T, entry Entry, relationship Relationship, resolved string, path ...string) {
	tester.Helper()
	if entry.Relationship != relationship || entry.Resolved != resolved || !slices.Equal(entry.Path, append([]string{}, path...)) {
		tester.Fatalf("%s = %s %q %v, want %s %q %v", entry.Artifact, entry.Relationship, entry.Resolved, entry.Path, relationship, resolved, path)
	}
}

const uvLock = `
version = 1
requires-python = ">=3.10"

[[package]]
name = "demo"
version = "0.1.0"
source = { virtual = "." }
dependencies = [{ name = "requests" }, { name = "Flask" }]

[package.dev-dependencies]
dev = [{ name = "pytest" }]

[package.metadata]
requires-dist = [{ name = "requests", specifier = ">=2.31" }]

[[package]]
name = "requests"
version = "2.31.0"
source = { registry = "https://pypi.org/simple" }
dependencies = [{ name = "urllib3" }, { name = "certifi" }]

[[package]]
name = "flask"
version = "3.0.0"
source = { registry = "https://pypi.org/simple" }
dependencies = [{ name = "werkzeug" }]

[[package]]
name = "werkzeug"
version = "3.0.1"
source = { registry = "https://pypi.org/simple" }
dependencies = [{ name = "markupsafe" }]

[[package]]
name = "markupsafe"
version = "2.1.3"
source = { registry = "https://pypi.org/simple" }

[[package]]
name = "urllib3"
version = "2.0.7"
source = { registry = "https://pypi.org/simple" }

[[package]]
name = "certifi"
version = "2023.7.22"
source = { registry = "https://pypi.org/simple" }

[[package]]
name = "pytest"
version = "7.4.3"
source = { registry = "https://pypi.org/simple" }
dependencies = [{ name = "pluggy" }]

[[package]]
name = "pluggy"
version = "1.3.0"
source = { registry = "https://pypi.org/simple" }
`

func TestUVLockDirectAndTransitive(tester *testing.T) {
	inventory, err := Parse(KindUVLock, "uv.lock", []byte(uvLock))
	if err != nil {
		tester.Fatal(err)
	}
	if len(inventory.Find("", "demo")) != 0 {
		tester.Fatal("the workspace member must not be reported as a package")
	}
	expect(tester, python(tester, inventory, "requests"), Direct, "2.31.0")
	expect(tester, python(tester, inventory, "flask"), Direct, "3.0.0")
	expect(tester, python(tester, inventory, "pytest"), Direct, "7.4.3")
	expect(tester, python(tester, inventory, "urllib3"), Transitive, "2.0.7", "requests")
	expect(tester, python(tester, inventory, "markupsafe"), Transitive, "2.1.3", "flask", "werkzeug")
	expect(tester, python(tester, inventory, "pluggy"), Transitive, "1.3.0", "pytest")
	if got := python(tester, inventory, "requests"); got.Requested != ">=2.31" || got.Evidence != Locked {
		tester.Fatalf("requests requested/evidence = %q %q", got.Requested, got.Evidence)
	}
	if inventory.Complete {
		tester.Fatal("a lock is not a complete resolved tree")
	}
}

func TestUVLockWithoutMemberIsUnknown(tester *testing.T) {
	text := strings.Replace(uvLock, `source = { virtual = "." }`, `source = { registry = "x" }`, 1)
	inventory, err := Parse(KindUVLock, "uv.lock", []byte(text))
	if err != nil {
		tester.Fatal(err)
	}
	if entry := python(tester, inventory, "markupsafe"); entry.Relationship == Direct {
		tester.Fatalf("markupsafe must not be direct: %+v", entry)
	}
	if !slices.ContainsFunc(inventory.Warnings, func(warning string) bool { return strings.Contains(warning, "not known") }) {
		tester.Fatalf("expected a warning that direct dependencies are not known: %v", inventory.Warnings)
	}
}

const poetryLock = `
[[package]]
name = "requests"
version = "2.31.0"
[package.dependencies]
urllib3 = ">=1.21"
certifi = ">=2017"

[[package]]
name = "urllib3"
version = "2.0.7"

[[package]]
name = "certifi"
version = "2023.7.22"

[[package]]
name = "Pytest"
version = "7.4.3"
groups = ["dev"]
`

const poetryPyproject = `
[tool.poetry]
name = "demo"
[tool.poetry.dependencies]
python = "^3.10"
requests = "^2.31"
[tool.poetry.group.dev.dependencies]
pytest = "^7"
`

func TestPoetryLockUsesSiblingPyproject(tester *testing.T) {
	root := writeTree(tester, map[string]string{"poetry.lock": poetryLock, "pyproject.toml": poetryPyproject})
	inventory, err := ReadFile(filepath.Join(root, "poetry.lock"), "")
	if err != nil {
		tester.Fatal(err)
	}
	expect(tester, python(tester, inventory, "requests"), Direct, "2.31.0")
	expect(tester, python(tester, inventory, "urllib3"), Transitive, "2.0.7", "requests")
	pytest := python(tester, inventory, "pytest")
	expect(tester, pytest, Direct, "7.4.3")
	if pytest.Scope != "dev" {
		tester.Fatalf("pytest scope = %q", pytest.Scope)
	}
}

func TestPoetryLockWithoutPyprojectDoesNotGuess(tester *testing.T) {
	inventory, err := Parse(KindPoetryLock, "poetry.lock", []byte(poetryLock))
	if err != nil {
		tester.Fatal(err)
	}
	if entry := python(tester, inventory, "urllib3"); entry.Relationship == Direct {
		tester.Fatalf("urllib3 must not be direct: %+v", entry)
	}
	if len(inventory.Warnings) == 0 {
		tester.Fatal("expected a warning that direct dependencies are unknown")
	}
}

func TestPDMLock(tester *testing.T) {
	lock := `
[[package]]
name = "requests"
version = "2.31.0"
groups = ["default"]
dependencies = ["urllib3<3,>=1.21", "certifi>=2017; python_version >= '3'"]

[[package]]
name = "urllib3"
version = "2.0.7"
groups = ["default"]

[[package]]
name = "certifi"
version = "2023.7.22"
groups = ["default"]
`
	root := writeTree(tester, map[string]string{
		"pdm.lock":       lock,
		"pyproject.toml": "[project]\nname = \"demo\"\ndependencies = [\"requests>=2.31\"]\n",
	})
	inventory, err := ReadFile(filepath.Join(root, "pdm.lock"), "")
	if err != nil {
		tester.Fatal(err)
	}
	expect(tester, python(tester, inventory, "requests"), Direct, "2.31.0")
	expect(tester, python(tester, inventory, "certifi"), Transitive, "2023.7.22", "requests")
}

func TestPylock(tester *testing.T) {
	lock := `
lock-version = "1.0"
[[packages]]
name = "requests"
version = "2.31.0"
dependencies = [{name = "urllib3"}]
[[packages]]
name = "urllib3"
version = "2.0.7"
`
	root := writeTree(tester, map[string]string{
		"pylock.toml":    lock,
		"pyproject.toml": "[project]\nname = \"demo\"\ndependencies = [\"requests\"]\n",
	})
	inventory, err := ReadFile(filepath.Join(root, "pylock.toml"), "")
	if err != nil {
		tester.Fatal(err)
	}
	expect(tester, python(tester, inventory, "requests"), Direct, "2.31.0")
	expect(tester, python(tester, inventory, "urllib3"), Transitive, "2.0.7", "requests")
}

func TestPipfileLockWithoutEdges(tester *testing.T) {
	lock := `{"default": {"requests": {"version": "==2.31.0"}, "urllib3": {"version": "==2.0.7"}}, "develop": {"pytest": {"version": "==7.4.3"}}}`
	pipfile := "[packages]\nrequests = \"*\"\n[dev-packages]\npytest = \"*\"\n"
	root := writeTree(tester, map[string]string{"Pipfile.lock": lock, "Pipfile": pipfile})
	inventory, err := ReadFile(filepath.Join(root, "Pipfile.lock"), "")
	if err != nil {
		tester.Fatal(err)
	}
	expect(tester, python(tester, inventory, "requests"), Direct, "2.31.0")
	expect(tester, python(tester, inventory, "pytest"), Direct, "7.4.3")
	expect(tester, python(tester, inventory, "urllib3"), Transitive, "2.0.7")
}

func TestPyprojectDeclaresEveryTable(tester *testing.T) {
	text := `
[project]
name = "demo"
dependencies = ["Requests[socks]>=2.31 ; python_version >= '3.8'", "Django_Rest.Framework==3.14.0"]
[project.optional-dependencies]
cli = ["click>=8"]
[dependency-groups]
test = ["pytest>=7"]
[build-system]
requires = ["setuptools"]
`
	inventory, err := Parse(KindPyproject, "pyproject.toml", []byte(text))
	if err != nil {
		tester.Fatal(err)
	}
	for name, want := range map[string]string{"requests": ">=2.31", "django-rest-framework": "==3.14.0", "click": ">=8", "pytest": ">=7"} {
		entry := python(tester, inventory, name)
		if entry.Relationship != Direct || entry.Evidence != Declared || entry.Resolved != "" || entry.Requested != want {
			tester.Fatalf("%s = %+v, want declared direct %q", name, entry, want)
		}
	}
	if len(inventory.Find("", "setuptools")) != 0 {
		tester.Fatal("build requirements are not dependencies")
	}
}

func TestSetupCfg(tester *testing.T) {
	text := "[metadata]\nname = demo\n\n[options]\ninstall_requires =\n    requests>=2.31\n    Click\n\n[options.extras_require]\ndev =\n    pytest\n"
	inventory, err := Parse(KindSetupCfg, "setup.cfg", []byte(text))
	if err != nil {
		tester.Fatal(err)
	}
	for _, name := range []string{"requests", "click", "pytest"} {
		expect(tester, python(tester, inventory, name), Direct, "")
	}
	if python(tester, inventory, "pytest").Scope != "optional:dev" {
		tester.Fatal("extras_require scope is optional:<extra>")
	}
}

func TestRequirementsPlainIsDeclared(tester *testing.T) {
	text := "# deps\nrequests>=2.31\nflask==3.0.0  # web\n-e git+https://example.com/x.git#egg=Local_Pkg\n--index-url https://example.com/simple\n"
	inventory, err := Parse(KindRequirements, "requirements.txt", []byte(text))
	if err != nil {
		tester.Fatal(err)
	}
	for _, name := range []string{"requests", "flask", "local-pkg"} {
		entry := python(tester, inventory, name)
		if entry.Evidence != Declared || entry.Relationship != Direct || entry.Resolved != "" {
			tester.Fatalf("%s = %+v", name, entry)
		}
	}
}

const compiled = `#
# This file is autogenerated by pip-compile with Python 3.11
#
requests==2.31.0
    # via -r requirements.in
certifi==2023.7.22
    # via requests
urllib3==2.0.7
    # via
    #   requests
    #   other
other==1.0
    # via -r requirements.in
`

func TestRequirementsPipCompileViaGivesPaths(tester *testing.T) {
	inventory, err := Parse(KindRequirements, "requirements.txt", []byte(compiled))
	if err != nil {
		tester.Fatal(err)
	}
	expect(tester, python(tester, inventory, "requests"), Direct, "2.31.0")
	expect(tester, python(tester, inventory, "other"), Direct, "1.0")
	expect(tester, python(tester, inventory, "certifi"), Transitive, "2023.7.22", "requests")
	expect(tester, python(tester, inventory, "urllib3"), Transitive, "2.0.7", "other")
	if python(tester, inventory, "certifi").Evidence != Locked {
		tester.Fatal("pins in a compiled file are locked")
	}
}

func TestRequirementsFreezeWithoutManifestIsUnknown(tester *testing.T) {
	text := "requests==2.31.0 \\\n    --hash=sha256:aa\ncertifi==2023.7.22 \\\n    --hash=sha256:bb\n"
	inventory, err := Parse(KindRequirements, "requirements.txt", []byte(text))
	if err != nil {
		tester.Fatal(err)
	}
	for _, name := range []string{"requests", "certifi"} {
		entry := python(tester, inventory, name)
		if entry.Relationship != Unknown || entry.Resolved == "" || entry.Evidence != Locked {
			tester.Fatalf("%s = %+v, want locked unknown", name, entry)
		}
	}
}

func TestRequirementsIncludeStaysInsideTheDirectory(tester *testing.T) {
	root := writeTree(tester, map[string]string{
		"app/requirements.txt": "-r base.txt\n-r ../secret.txt\nflask\n",
		"app/base.txt":         "requests\n",
		"secret.txt":           "stolen\n",
	})
	inventory, err := ReadFile(filepath.Join(root, "app", "requirements.txt"), "")
	if err != nil {
		tester.Fatal(err)
	}
	python(tester, inventory, "requests")
	python(tester, inventory, "flask")
	if len(inventory.Find("", "stolen")) != 0 {
		tester.Fatal("an include outside the file's directory must not be read")
	}
	if !slices.ContainsFunc(inventory.Warnings, func(warning string) bool { return strings.Contains(warning, "secret.txt") }) {
		tester.Fatalf("expected a warning for the skipped include: %v", inventory.Warnings)
	}
}

func TestRequirementsIncludeCycleTerminates(tester *testing.T) {
	root := writeTree(tester, map[string]string{"requirements.txt": "-r requirements.txt\nflask\n"})
	inventory, err := ReadFile(filepath.Join(root, "requirements.txt"), "")
	if err != nil {
		tester.Fatal(err)
	}
	python(tester, inventory, "flask")
}

func TestDetectPythonKind(tester *testing.T) {
	for name, want := range map[string]Kind{
		"uv.lock": KindUVLock, "poetry.lock": KindPoetryLock, "pdm.lock": KindPDMLock, "pylock.toml": KindPylock,
		"pylock.dev.toml": KindPylock, "Pipfile.lock": KindPipfileLock, "Pipfile": KindPipfile,
		"pyproject.toml": KindPyproject, "setup.cfg": KindSetupCfg, "requirements.txt": KindRequirements,
		"requirements-dev.in": KindRequirements, "gradle.lockfile": KindGradleLockfile, "pom.xml": KindStaticBuild,
	} {
		if got := DetectKind("/some/dir/"+name, nil); got != want {
			tester.Errorf("DetectKind(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestDiscoverPrefersLockAndSkipsVendoredDirectories(tester *testing.T) {
	root := writeTree(tester, map[string]string{
		"uv.lock":                           uvLock,
		"pyproject.toml":                    "[project]\nname = \"demo\"\ndependencies = [\"declared-only\"]\n",
		"service/requirements.txt":          "gunicorn\n",
		"node_modules/pkg/requirements.txt": "ignored\n",
		".venv/lib/pyproject.toml":          "[project]\ndependencies = [\"ignored\"]\n",
		"maven/pom.xml":                     "<project><dependencies><dependency><groupId>org.x</groupId><artifactId>y</artifactId><version>1</version></dependency></dependencies></project>",
		"java/build.gradle":                 "dependencies { implementation 'org.z:w:2' }\n",
		"java/gradle.lockfile":              "org.apache.logging.log4j:log4j-core:2.14.1=runtimeClasspath\n",
	})
	found, err := Discover(root)
	if err != nil {
		tester.Fatal(err)
	}
	if got := found.Inventory.Find("", "declared-only"); len(got) != 0 {
		tester.Fatalf("the manifest beside a lock must not be read: %+v", got)
	}
	for _, name := range []string{"ignored"} {
		if len(found.Inventory.Find("", name)) != 0 {
			tester.Fatalf("%s came from a skipped directory", name)
		}
	}
	expect(tester, python(tester, found.Inventory, "urllib3"), Transitive, "2.0.7", "requests")
	python(tester, found.Inventory, "gunicorn")
	if len(found.Inventory.Find("org.x", "y")) != 1 {
		tester.Fatal("pom.xml dependency missing")
	}
	if len(found.Inventory.Find("org.apache.logging.log4j", "log4j-core")) == 0 {
		tester.Fatal("gradle lockfile dependency missing")
	}
	if len(found.Inventory.Find("org.z", "w")) != 0 {
		tester.Fatal("build.gradle must not be read beside a gradle lockfile")
	}
	for _, file := range found.Files {
		if strings.HasPrefix(file, "node_modules") || strings.HasPrefix(file, ".venv") || filepath.IsAbs(file) {
			tester.Fatalf("unexpected file listed: %s", file)
		}
	}
	for _, entry := range found.Inventory.Entries {
		if filepath.IsAbs(entry.Source) {
			tester.Fatalf("source must be relative to the root: %+v", entry)
		}
	}
}

func TestDiscoverReportsBrokenFileAndContinues(tester *testing.T) {
	root := writeTree(tester, map[string]string{"a/uv.lock": "this is = not [toml", "b/requirements.txt": "flask\n"})
	found, err := Discover(root)
	if err != nil {
		tester.Fatal(err)
	}
	python(tester, found.Inventory, "flask")
	if !slices.ContainsFunc(found.Inventory.Warnings, func(warning string) bool { return strings.Contains(warning, "a/uv.lock") }) {
		tester.Fatalf("expected a warning naming a/uv.lock: %v", found.Inventory.Warnings)
	}
}

const uvWorkspaceLock = `
version = 1

[manifest]
members = ["app", "shared"]

[[package]]
name = "app"
version = "1.0"
source = { virtual = "." }
dependencies = [{ name = "shared" }, { name = "requests" }]

[[package]]
name = "shared"
version = "1.0"
source = { editable = "packages/shared" }
dependencies = [{ name = "attrs" }]

[[package]]
name = "requests"
version = "2.31.0"
source = { registry = "https://pypi.org/simple" }
dependencies = [{ name = "urllib3" }]

[[package]]
name = "urllib3"
version = "2.0.7"
source = { registry = "https://pypi.org/simple" }

[[package]]
name = "attrs"
version = "23.1.0"
source = { registry = "https://pypi.org/simple" }
`

func TestUVLockWorkspaceMembersAreNotPackages(tester *testing.T) {
	inventory, err := Parse(KindUVLock, "uv.lock", []byte(uvWorkspaceLock))
	if err != nil {
		tester.Fatal(err)
	}
	if len(inventory.Warnings) != 0 {
		tester.Fatalf("a member that depends on another member must not warn: %v", inventory.Warnings)
	}
	for _, member := range []string{"app", "shared"} {
		if len(inventory.Find("", member)) != 0 {
			tester.Fatalf("workspace member %s must not be reported as a package", member)
		}
	}
	expect(tester, python(tester, inventory, "attrs"), Direct, "23.1.0")
	expect(tester, python(tester, inventory, "requests"), Direct, "2.31.0")
	expect(tester, python(tester, inventory, "urllib3"), Transitive, "2.0.7", "requests")
}

func warned(inventory Inventory, fragments ...string) bool {
	return slices.ContainsFunc(inventory.Warnings, func(warning string) bool {
		for _, fragment := range fragments {
			if !strings.Contains(warning, fragment) {
				return false
			}
		}
		return true
	})
}

func TestDiscoverManifestBeatsRequirementsAndWarnsWithoutLock(tester *testing.T) {
	root := writeTree(tester, map[string]string{
		"pyproject.toml":   "[project]\nname = \"demo\"\ndependencies = [\"fastapi>=0.1\"]\n",
		"requirements.txt": "stale-package\n",
	})
	found, err := Discover(root)
	if err != nil {
		tester.Fatal(err)
	}
	if len(found.Inventory.Find("", "stale-package")) != 0 {
		tester.Fatal("requirements.txt must not be read beside a pyproject.toml that declares dependencies")
	}
	if got := python(tester, found.Inventory, "fastapi"); got.Evidence != Declared || got.Relationship != Direct {
		tester.Fatalf("fastapi = %+v", got)
	}
	if !warned(found.Inventory, "pyproject.toml", "no lock file", "transitive") {
		tester.Fatalf("expected a no-lock warning: %v", found.Inventory.Warnings)
	}
}

func TestDiscoverFallsThroughEmptyManifestToRequirements(tester *testing.T) {
	root := writeTree(tester, map[string]string{
		"pyproject.toml":   "[tool.ruff]\nline-length = 100\n",
		"requirements.txt": "flask==3.0.0\n",
	})
	found, err := Discover(root)
	if err != nil {
		tester.Fatal(err)
	}
	python(tester, found.Inventory, "flask")
	if !warned(found.Inventory, "pyproject.toml", "no dependencies declared") {
		tester.Fatalf("expected a warning for the empty manifest: %v", found.Inventory.Warnings)
	}
}

func TestDiscoverFallsBackWhenLockIsBroken(tester *testing.T) {
	root := writeTree(tester, map[string]string{
		"uv.lock":        "this is = not [toml",
		"pyproject.toml": "[project]\nname = \"demo\"\ndependencies = [\"flask\"]\n",
	})
	found, err := Discover(root)
	if err != nil {
		tester.Fatal(err)
	}
	python(tester, found.Inventory, "flask")
	if !warned(found.Inventory, "uv.lock") {
		tester.Fatalf("expected a warning naming uv.lock: %v", found.Inventory.Warnings)
	}
}

func TestDiscoverWarnsWhenNoDependencyFileExists(tester *testing.T) {
	root := writeTree(tester, map[string]string{"src/app.py": "print('hi')\n"})
	found, err := Discover(root)
	if err != nil {
		tester.Fatal(err)
	}
	if len(found.Inventory.Entries) != 0 || !warned(found.Inventory, "library or a sample program") {
		tester.Fatalf("entries=%d warnings=%v", len(found.Inventory.Entries), found.Inventory.Warnings)
	}
}

func TestDiscoverLockSuppressesNoLockWarning(tester *testing.T) {
	root := writeTree(tester, map[string]string{"uv.lock": uvLock, "pyproject.toml": "[project]\nname = \"demo\"\ndependencies = [\"requests\"]\n"})
	found, err := Discover(root)
	if err != nil {
		tester.Fatal(err)
	}
	if warned(found.Inventory, "no lock file") {
		tester.Fatalf("unexpected warning: %v", found.Inventory.Warnings)
	}
}
