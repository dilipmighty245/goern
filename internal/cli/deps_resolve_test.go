package cli

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

const resolveWebGraph = `{"nodes":[` +
	`{"versionKey":{"system":"PYPI","name":"web","version":"2.0"},"relation":"SELF"},` +
	`{"versionKey":{"system":"PYPI","name":"leaf","version":"1.1"},"relation":"DIRECT"}],` +
	`"edges":[{"fromNode":0,"toNode":1,"requirement":">=1"}]}`

func registryServer(tester *testing.T) (*httptest.Server, *atomic.Int64) {
	tester.Helper()
	var hits atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		hits.Add(1)
		switch request.URL.Path {
		case "/pypi/web/json":
			_, _ = writer.Write([]byte(`{"releases":{"1.0":[{"yanked":false}],"2.0":[{"yanked":false}]}}`))
		case "/v3/systems/pypi/packages/web/versions/2.0:dependencies":
			_, _ = writer.Write([]byte(resolveWebGraph))
		default:
			http.NotFound(writer, request)
		}
	}))
	tester.Cleanup(server.Close)
	return server, &hits
}

func TestDepsCommandResolveInfersTransitiveDependencies(tester *testing.T) {
	server, hits := registryServer(tester)
	tester.Setenv("GOERN_PYPI_URL", server.URL)
	tester.Setenv("GOERN_DEPSDEV_URL", server.URL)
	root := tester.TempDir()
	writeFile(tester, filepath.Join(root, "requirements.txt"), "web>=1\nprivate-pkg\n")
	cache := filepath.Join(root, "cache")

	plain := requireSuccess(tester, "deps", root, "--resolve-cache", cache)
	if hits.Load() != 0 {
		tester.Fatalf("deps without --resolve made %d requests", hits.Load())
	}
	if !strings.Contains(plain, "no lock file for") || strings.Contains(plain, "inferred") && !strings.Contains(plain, "NOTE") {
		tester.Fatalf("unexpected output without --resolve:\n%s", plain)
	}

	record := decodeLines(tester, requireSuccess(tester, "deps", root, "--json", "--resolve", "--resolve-cache", cache, "--resolve-exclude", "private-pkg"))[0]
	if summary, _ := record["summary"].(map[string]any); summary["direct"] != float64(2) || summary["transitive"] != float64(1) {
		tester.Fatalf("summary: %v", record["summary"])
	}
	var leaf, web, private map[string]any
	for _, raw := range record["entries"].([]any) {
		entry := raw.(map[string]any)
		switch entry["artifact"] {
		case "leaf":
			leaf = entry
		case "web":
			web = entry
		case "private-pkg":
			private = entry
		}
	}
	if web == nil || web["resolved_version"] != "2.0" || web["evidence"] != "inferred" {
		tester.Fatalf("web: %v", web)
	}
	if leaf == nil || leaf["relationship"] != "TRANSITIVE" || leaf["evidence"] != "inferred" || leaf["resolved_version"] != "1.1" {
		tester.Fatalf("leaf: %v", leaf)
	}
	if private == nil || private["evidence"] != "declared" {
		tester.Fatalf("an excluded package must stay declared: %v", private)
	}
	warnings := strings.Join(toStrings(record["warnings"]), "\n")
	for _, want := range []string{"private-pkg: not looked up: excluded", "inferred from PyPI and deps.dev metadata", "no lock file for"} {
		if !strings.Contains(warnings, want) {
			tester.Fatalf("missing warning %q in:\n%s", want, warnings)
		}
	}

	text := requireSuccess(tester, "deps", root, "--resolve", "--resolve-cache", cache, "--resolve-exclude", "private-pkg")
	if !strings.Contains(text, "TRANSITIVE") || !strings.Contains(text, "inferred") || !strings.Contains(text, "web") {
		tester.Fatalf("text output:\n%s", text)
	}
}

func TestDepsCommandResolveLeavesLockFilesAlone(tester *testing.T) {
	server, hits := registryServer(tester)
	tester.Setenv("GOERN_PYPI_URL", server.URL)
	tester.Setenv("GOERN_DEPSDEV_URL", server.URL)
	root := tester.TempDir()
	writeFile(tester, filepath.Join(root, "pylock.toml"), "[[packages]]\nname = \"web\"\nversion = \"1.0\"\n")
	writeFile(tester, filepath.Join(root, "pyproject.toml"), "[project]\nname = \"demo\"\ndependencies = [\"web\"]\n")
	record := decodeLines(tester, requireSuccess(tester, "deps", root, "--json", "--resolve", "--resolve-cache", ""))[0]
	for _, raw := range record["entries"].([]any) {
		if evidence := raw.(map[string]any)["evidence"]; evidence != "locked" {
			tester.Fatalf("a lock file must win, got evidence %v in %v", evidence, record)
		}
	}
	if hits.Load() != 0 {
		tester.Fatalf("a locked repository made %d requests", hits.Load())
	}
}

func TestDepsCommandResolveRejectsBadTimeout(tester *testing.T) {
	root := tester.TempDir()
	writeFile(tester, filepath.Join(root, "requirements.txt"), "web\n")
	if code, _, _ := invoke(tester.Context(), "deps", root, "--resolve", "--resolve-timeout", "0s"); code != 2 {
		tester.Fatalf("exit code = %d, want 2", code)
	}
}

func toStrings(value any) []string {
	var out []string
	items, _ := value.([]any)
	for _, item := range items {
		text, _ := item.(string)
		out = append(out, text)
	}
	return out
}

func gradleRegistry(tester *testing.T) *httptest.Server {
	tester.Helper()
	const bomPath = "/v3/systems/maven/packages/org.example%3Abom/versions/1.0:requirements"
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.EscapedPath() {
		case bomPath:
			_, _ = writer.Write([]byte(`{"maven":{"dependencyManagement":[` +
				`{"resolvedName":"org.example:core","resolvedVersion":"3.1"}]}}`))
		case "/v3/systems/maven/packages/org.example%3Acore/versions/3.1:dependencies":
			_, _ = writer.Write([]byte(`{"nodes":[` +
				`{"versionKey":{"system":"MAVEN","name":"org.example:core","version":"3.1"},"relation":"SELF"},` +
				`{"versionKey":{"system":"MAVEN","name":"org.example:util","version":"2.0"},"relation":"DIRECT"}],` +
				`"edges":[{"fromNode":0,"toNode":1,"requirement":"2.0"}]}`))
		default:
			http.NotFound(writer, request)
		}
	}))
	tester.Cleanup(server.Close)
	return server
}

func TestDepsCommandResolveBomSuppliesGradleVersions(tester *testing.T) {
	server := gradleRegistry(tester)
	tester.Setenv("GOERN_PYPI_URL", server.URL)
	tester.Setenv("GOERN_DEPSDEV_URL", server.URL)
	root := tester.TempDir()
	writeFile(tester, filepath.Join(root, "settings.gradle"), "")
	writeFile(tester, filepath.Join(root, "build.gradle"), "dependencies {\n    implementation 'org.example:core'\n    implementation 'com.private:thing:1.0'\n}\n")
	cache := filepath.Join(root, "cache")

	record := decodeLines(tester, requireSuccess(tester, "deps", root, "--json", "--resolve", "--resolve-cache", cache,
		"--resolve-bom", "org.example:bom:1.0"))[0]
	versions := map[string]string{}
	for _, raw := range record["entries"].([]any) {
		entry := raw.(map[string]any)
		versions[entry["group"].(string)+":"+entry["artifact"].(string)] = entry["resolved_version"].(string) + "/" + entry["evidence"].(string)
	}
	if versions["org.example:core"] != "3.1/inferred" || versions["org.example:util"] != "2.0/inferred" {
		tester.Fatalf("versions: %v", versions)
	}
	if !strings.HasSuffix(versions["com.private:thing"], "/declared") {
		tester.Fatalf("an artifact deps.dev does not know must stay declared: %v", versions)
	}

	without := requireSuccess(tester, "deps", root, "--json", "--resolve", "--resolve-cache", cache)
	if strings.Contains(without, `"org.example"`) && strings.Contains(without, "3.1") {
		tester.Fatalf("without --resolve-bom there is no version to look up:\n%s", without)
	}
}

func TestDepsCommandRejectsBadResolveBom(tester *testing.T) {
	for _, arguments := range [][]string{
		{"deps", ".", "--resolve", "--resolve-bom", "not-a-coordinate"},
		{"deps", ".", "--resolve-bom", "a:b:1"},
	} {
		code, _, diagnostic := invoke(context.Background(), arguments...)
		if code != 2 || !strings.Contains(diagnostic, "--resolve-bom") {
			tester.Errorf("%v: code=%d diagnostic=%q", arguments, code, diagnostic)
		}
	}
}

func TestDepsCommandNetworkLogListsEveryRequest(tester *testing.T) {
	server := gradleRegistry(tester)
	tester.Setenv("GOERN_DEPSDEV_URL", server.URL)
	root := tester.TempDir()
	writeFile(tester, filepath.Join(root, "build.gradle"), "dependencies {\n    implementation 'org.example:core'\n}\n")
	cache := filepath.Join(root, "cache")
	logPath := filepath.Join(root, "network.log")
	arguments := []string{"deps", root, "--json", "--resolve", "--resolve-cache", cache, "--resolve-bom", "org.example:bom:1.0", "--network-log", logPath}

	requireSuccess(tester, arguments...)
	first := readLog(tester, logPath)
	for _, want := range []string{"network", server.URL + "/v3/systems/maven/packages/org.example%3Abom/versions/1.0:requirements", ":dependencies", "HTTP 200"} {
		if !strings.Contains(first, want) {
			tester.Fatalf("missing %q in network log:\n%s", want, first)
		}
	}
	requireSuccess(tester, arguments...)
	second := readLog(tester, logPath)
	if strings.Contains(second, "network ") || !strings.Contains(second, "cache ") {
		tester.Fatalf("a second run must be served from the cache:\n%s", second)
	}
	code, _, diagnostic := invoke(context.Background(), "deps", root, "--network-log", logPath)
	if code != 2 || !strings.Contains(diagnostic, "--network-log needs --resolve") {
		tester.Fatalf("code=%d diagnostic=%q", code, diagnostic)
	}
}

func readLog(tester *testing.T, path string) string {
	tester.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		tester.Fatal(err)
	}
	return string(data)
}
