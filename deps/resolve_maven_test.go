package deps

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const bootBom = "/v3/systems/maven/packages/org.springframework.boot:spring-boot-dependencies/versions/2.1.0.RELEASE:requirements"

func managementDocument(entries ...string) string {
	return `{"maven":{"dependencyManagement":[` + strings.Join(entries, ",") + `]}}`
}

func managed(name, version string) string {
	return `{"resolvedName":"` + name + `","resolvedVersion":"` + version + `","resolvedScope":"","resolvedType":"jar"}`
}

func importedBom(name, version string) string {
	return `{"resolvedName":"` + name + `","resolvedVersion":"` + version + `","resolvedScope":"import","resolvedType":"pom"}`
}

// mavenServer serves the deps.dev paths that the Maven resolution reads, and counts the requests.
func mavenServer(tester *testing.T) (ResolveOptions, *atomic.Int64) {
	tester.Helper()
	var hits atomic.Int64
	documents := map[string]string{
		bootBom: managementDocument(
			managed("org.springframework.boot:spring-boot-starter-web", "2.1.0.RELEASE"),
			managed("org.springframework.boot:spring-boot-starter", "2.1.0.RELEASE"),
			`{"resolvedName":"","resolvedVersion":""}`,
			importedBom("com.example:imported-bom", "1.0"),
		),
		"/v3/systems/maven/packages/com.example:imported-bom/versions/1.0:requirements": managementDocument(
			managed("org.imported:thing", "7.1"),
			managed("org.springframework.boot:spring-boot-starter-web", "0.0.1"),
			importedBom("org.springframework.boot:spring-boot-dependencies", "2.1.0.RELEASE"),
		),
		"/v3/systems/maven/packages/org.springframework.boot:spring-boot-starter-web/versions/2.1.0.RELEASE:dependencies": depsDevGraph(
			[]string{"org.springframework.boot:spring-boot-starter-web 2.1.0.RELEASE SELF", "org.springframework.boot:spring-boot-starter 2.1.0.RELEASE DIRECT", "org.yaml:snakeyaml 1.23 INDIRECT"},
			[][3]string{{"0", "1", "2.1.0.RELEASE"}, {"1", "2", "1.23"}}),
		"/v3/systems/maven/packages/com.squareup.okhttp3:okhttp/versions/4.9.0:dependencies": depsDevGraph(
			[]string{"com.squareup.okhttp3:okhttp 4.9.0 SELF"}, nil),
		"/v3/systems/maven/packages/com.fasterxml.jackson.core:jackson-databind/versions/2.9.7:dependencies": depsDevGraph(
			[]string{"com.fasterxml.jackson.core:jackson-databind 2.9.7 SELF"}, nil),
		"/v3/systems/maven/packages/org.imported:thing/versions/7.1:dependencies": depsDevGraph(
			[]string{"org.imported:thing 7.1 SELF"}, nil),
	}
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		hits.Add(1)
		text, ok := documents[request.URL.Path]
		if !ok {
			http.NotFound(writer, request)
			return
		}
		_, _ = writer.Write([]byte(text))
	}))
	tester.Cleanup(server.Close)
	return ResolveOptions{DepsDevURL: server.URL, RetryDelay: time.Millisecond}, &hits
}

const gradleFixture = `plugins {
    id 'org.springframework.boot' version '2.1.0.RELEASE'
}
ext {
    okhttpVersion = '4.9.0'
}
dependencies {
    implementation 'org.springframework.boot:spring-boot-starter-web'
    implementation "com.squareup.okhttp3:okhttp:${okhttpVersion}"
    implementation "com.fasterxml.jackson.core:jackson-databind:$jacksonVersion"
    implementation 'com.corp:private-lib:1.0'
    implementation 'org.unmanaged:thing'
}
`

func gradleInventory(tester *testing.T, files map[string]string) Inventory {
	tester.Helper()
	found, err := Discover(writeTree(tester, files))
	if err != nil {
		tester.Fatal(err)
	}
	return found.Inventory
}

func findEntry(inventory Inventory, group, artifact string) (Entry, bool) {
	for _, entry := range inventory.Entries {
		if entry.Group == group && entry.Artifact == artifact {
			return entry, true
		}
	}
	return Entry{}, false
}

func joinedWarnings(inventory Inventory) string { return strings.Join(inventory.Warnings, "\n") }

func TestResolveGradleUsesBootBomAndProperties(tester *testing.T) {
	options, _ := mavenServer(tester)
	inventory := gradleInventory(tester, map[string]string{
		"settings.gradle":   "rootProject.name = 'demo'\n",
		"gradle.properties": "jacksonVersion=2.9.7\n",
		"build.gradle":      gradleFixture,
	})
	if len(inventory.Boms) != 1 || inventory.Boms[0].Coordinate() != "org.springframework.boot:spring-boot-dependencies:2.1.0.RELEASE" {
		tester.Fatalf("boms: %+v", inventory.Boms)
	}
	resolved := Resolve(context.Background(), inventory, options)

	web, ok := findEntry(resolved, "org.springframework.boot", "spring-boot-starter-web")
	if !ok || web.Resolved != "2.1.0.RELEASE" || web.Evidence != Inferred || web.Relationship != Direct ||
		!strings.Contains(web.Reason, "managed by BOM org.springframework.boot:spring-boot-dependencies:2.1.0.RELEASE") {
		tester.Fatalf("starter-web: %+v", web)
	}
	snake, ok := findEntry(resolved, "org.yaml", "snakeyaml")
	wantPath := []string{"org.springframework.boot:spring-boot-starter-web", "org.springframework.boot:spring-boot-starter"}
	if !ok || snake.Relationship != Transitive || snake.Evidence != Inferred || snake.Resolved != "1.23" || !reflect.DeepEqual(snake.Path, wantPath) {
		tester.Fatalf("snakeyaml: %+v", snake)
	}
	okhttp, _ := findEntry(resolved, "com.squareup.okhttp3", "okhttp")
	if okhttp.Resolved != "4.9.0" || okhttp.Requested != "4.9.0" || okhttp.Reason != "declared version; dependencies from deps.dev" {
		tester.Fatalf("a version from an ext property must be substituted: %+v", okhttp)
	}
	jackson, _ := findEntry(resolved, "com.fasterxml.jackson.core", "jackson-databind")
	if jackson.Resolved != "2.9.7" {
		tester.Fatalf("a version from gradle.properties must be substituted: %+v", jackson)
	}
	private, _ := findEntry(resolved, "com.corp", "private-lib")
	if private.Evidence != Declared || private.Resolved != "" {
		tester.Fatalf("an artifact deps.dev does not know must stay declared: %+v", private)
	}
	unmanaged, _ := findEntry(resolved, "org.unmanaged", "thing")
	if unmanaged.Evidence != Declared {
		tester.Fatalf("an unmanaged artifact must stay declared: %+v", unmanaged)
	}
	text := joinedWarnings(resolved)
	for _, want := range []string{
		"com.corp:private-lib: not resolved",
		"1 dependencies declare no version and no known BOM manages them, so they stay declared: org.unmanaged:thing",
		"--resolve-bom",
		"inferred from deps.dev metadata, not from a resolved build",
		"Gradle conflict resolution",
	} {
		if !strings.Contains(text, want) {
			tester.Fatalf("missing warning %q in:\n%s", want, text)
		}
	}
	if len(resolved.Boms) != 1 {
		tester.Fatalf("Resolve must keep the BOMs: %+v", resolved.Boms)
	}
}

func TestResolveGradleUserBomWinsAndFollowsImports(tester *testing.T) {
	options, _ := mavenServer(tester)
	inventory := gradleInventory(tester, map[string]string{
		"build.gradle": "dependencies {\n    implementation 'org.imported:thing'\n    implementation 'org.springframework.boot:spring-boot-starter-web'\n}\n",
	})
	bom, err := ParseBom("org.springframework.boot:spring-boot-dependencies:2.1.0.RELEASE")
	if err != nil {
		tester.Fatal(err)
	}
	options.Boms = []Bom{bom}
	resolved := Resolve(context.Background(), inventory, options)
	thing, _ := findEntry(resolved, "org.imported", "thing")
	if thing.Resolved != "7.1" || !strings.Contains(thing.Reason, "BOM org.springframework.boot:spring-boot-dependencies:2.1.0.RELEASE") {
		tester.Fatalf("a version of an imported BOM: %+v", thing)
	}
	web, _ := findEntry(resolved, "org.springframework.boot", "spring-boot-starter-web")
	if web.Resolved != "2.1.0.RELEASE" {
		tester.Fatalf("a BOM's own version must win over an imported one: %+v", web)
	}
}

func TestResolveGradleBomThatCannotBeLoaded(tester *testing.T) {
	options, _ := mavenServer(tester)
	inventory := gradleInventory(tester, map[string]string{
		"build.gradle": "plugins { id 'org.springframework.boot' version '9.9.9' }\ndependencies {\n    implementation 'org.imported:thing'\n}\n",
	})
	resolved := Resolve(context.Background(), inventory, options)
	if thing, _ := findEntry(resolved, "org.imported", "thing"); thing.Evidence != Declared {
		tester.Fatalf("%+v", thing)
	}
	if text := joinedWarnings(resolved); !strings.Contains(text, "BOM org.springframework.boot:spring-boot-dependencies:9.9.9: deps.dev: BOM not found") {
		tester.Fatalf("a BOM that cannot be loaded must be reported:\n%s", text)
	}
}

func TestResolveGradleDynamicVersionStaysDeclared(tester *testing.T) {
	options, hits := mavenServer(tester)
	inventory := gradleInventory(tester, map[string]string{
		"build.gradle": "dependencies {\n    implementation 'org.example:lib:1.+'\n}\n",
	})
	resolved := Resolve(context.Background(), inventory, options)
	if lib, _ := findEntry(resolved, "org.example", "lib"); lib.Evidence != Declared {
		tester.Fatalf("%+v", lib)
	}
	if !strings.Contains(joinedWarnings(resolved), `org.example:lib: not resolved: version "1.+" is not a release`) {
		tester.Fatalf("warnings: %s", joinedWarnings(resolved))
	}
	if hits.Load() != 0 {
		tester.Fatalf("a dynamic version needs no request, made %d", hits.Load())
	}
}

func TestResolveGradleExcludeAndBomEntries(tester *testing.T) {
	options, _ := mavenServer(tester)
	inventory := gradleInventory(tester, map[string]string{
		"build.gradle": "dependencies {\n    implementation platform('org.springframework.boot:spring-boot-dependencies:2.1.0.RELEASE')\n" +
			"    implementation 'com.squareup.okhttp3:okhttp:4.9.0'\n    implementation 'com.fasterxml.jackson.core:jackson-databind:2.9.7'\n}\n",
	})
	options.Exclude = []string{"com.squareup"}
	resolved := Resolve(context.Background(), inventory, options)
	if okhttp, _ := findEntry(resolved, "com.squareup.okhttp3", "okhttp"); okhttp.Evidence != Declared {
		tester.Fatalf("a dotted group prefix must exclude: %+v", okhttp)
	}
	if jackson, _ := findEntry(resolved, "com.fasterxml.jackson.core", "jackson-databind"); jackson.Evidence != Inferred {
		tester.Fatalf("%+v", jackson)
	}
	bom, ok := findEntry(resolved, "org.springframework.boot", "spring-boot-dependencies")
	if !ok || bom.Evidence != Declared || !strings.HasPrefix(bom.Reason, "BOM:") {
		tester.Fatalf("a BOM entry is kept and not looked up: %+v", bom)
	}
	if !strings.Contains(joinedWarnings(resolved), "com.squareup.okhttp3:okhttp: not looked up: excluded") {
		tester.Fatalf("warnings: %s", joinedWarnings(resolved))
	}
}

func TestResolveGradleIsDeterministicAndCached(tester *testing.T) {
	files := map[string]string{"gradle.properties": "jacksonVersion=2.9.7\n", "build.gradle": gradleFixture}
	options, hits := mavenServer(tester)
	options.CacheDir = tester.TempDir()
	first := Resolve(context.Background(), gradleInventory(tester, files), options)
	requests := hits.Load()
	for range 3 {
		again := Resolve(context.Background(), gradleInventory(tester, files), options)
		if !reflect.DeepEqual(first.Entries, again.Entries) || !reflect.DeepEqual(first.Warnings, again.Warnings) {
			tester.Fatal("the result changed between runs")
		}
	}
	if hits.Load() != requests {
		tester.Fatalf("the cache must answer later runs: %d requests became %d", requests, hits.Load())
	}
}

func TestResolveGradleRequestBudget(tester *testing.T) {
	options, _ := mavenServer(tester)
	options.MaxRequests = 1
	inventory := gradleInventory(tester, map[string]string{"build.gradle": "dependencies {\n    implementation 'com.squareup.okhttp3:okhttp:4.9.0'\n    implementation 'org.imported:thing:7.1'\n}\n"})
	resolved := Resolve(context.Background(), inventory, options)
	if !strings.Contains(joinedWarnings(resolved), "request budget exhausted") {
		tester.Fatalf("warnings: %s", joinedWarnings(resolved))
	}
}

func TestResolveMavenPomWithBootParent(tester *testing.T) {
	options, _ := mavenServer(tester)
	inventory := gradleInventory(tester, map[string]string{"pom.xml": `<project>
  <parent><groupId>org.springframework.boot</groupId><artifactId>spring-boot-starter-parent</artifactId><version>${boot.version}</version></parent>
  <properties><boot.version>2.1.0.RELEASE</boot.version></properties>
  <dependencies>
    <dependency><groupId>org.springframework.boot</groupId><artifactId>spring-boot-starter-web</artifactId></dependency>
  </dependencies>
</project>`})
	resolved := Resolve(context.Background(), inventory, options)
	if web, _ := findEntry(resolved, "org.springframework.boot", "spring-boot-starter-web"); web.Resolved != "2.1.0.RELEASE" || web.Evidence != Inferred {
		tester.Fatalf("%+v", web)
	}
}
