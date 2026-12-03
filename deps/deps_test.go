package deps

import (
	"encoding/json"
	"strings"
	"testing"
)

const directTree = `
> Task :dependencies

------------------------------------------------------------
Root project 'demo'
------------------------------------------------------------

runtimeClasspath - Runtime classpath of source set 'main'.
+--- org.springframework.boot:spring-boot-starter-web:2.5.0
|    +--- org.springframework.boot:spring-boot-starter:2.5.0
|    |    \--- org.springframework.boot:spring-boot:2.5.0
|    \--- org.springframework:spring-web:5.3.7 (*)
+--- org.apache.logging.log4j:log4j-core:2.14.1
|    \--- org.apache.logging.log4j:log4j-api:2.14.1
\--- org.apache.logging.log4j:log4j-api:2.14.1 (*)

(*) - dependencies omitted (listed previously)
`

const forcedTree = `runtimeClasspath - Runtime classpath of source set 'main'.
+--- project :module-common
+--- org.springframework.boot:spring-boot-starter-log4j2:3.5.0
|    +--- org.apache.logging.log4j:log4j-slf4j2-impl:2.24.3
|    |    \--- org.apache.logging.log4j:log4j-api:2.24.3 -> 2.14.1
|    +--- org.apache.logging.log4j:log4j-core:2.25.4 -> 2.14.1
|    |    \--- org.apache.logging.log4j:log4j-api:2.25.4 -> 2.14.1 (*)
|    \--- org.apache.logging.log4j:log4j-jul:2.24.3
+--- org.example:strict:{strictly 1.2} -> 1.2
+--- org.example:managed -> 3.0
+--- org.example:constrained:1.0 (c)
\--- org.example:broken:1.0 FAILED
`

const forcedInsight = `org.apache.logging.log4j:log4j-core:2.14.1
   variant "runtime" [
      org.gradle.category = library
   ]
   Selection reasons:
      - Forced
      - By constraint : dependency was locked to version '2.14.1'
      - Selected by rule : eachDependency in build.gradle

org.apache.logging.log4j:log4j-core:2.25.4 -> 2.14.1
\--- org.springframework.boot:spring-boot-starter-log4j2:3.5.0
     \--- runtimeClasspath

A web-based, searchable dependency report is available by adding the --scan option.
`

func find(tester *testing.T, inventory Inventory, group, artifact string) Entry {
	tester.Helper()
	found := inventory.Find(group, artifact)
	if len(found) != 1 {
		tester.Fatalf("%s:%s entries = %d, want 1: %+v", group, artifact, len(found), found)
	}
	return found[0]
}

func TestGradleTreeDirect(tester *testing.T) {
	inventory, err := Parse(KindGradleTree, "deps.txt", []byte(directTree))
	if err != nil {
		tester.Fatal(err)
	}
	core := find(tester, inventory, "org.apache.logging.log4j", "log4j-core")
	if core.Relationship != Direct || core.Resolved != "2.14.1" || core.Requested != "2.14.1" || core.Evidence != Resolved || core.Scope != "runtimeClasspath" || core.Source != "deps.txt" {
		tester.Fatalf("core: %+v", core)
	}
	api := find(tester, inventory, "org.apache.logging.log4j", "log4j-api")
	if api.Relationship != Direct || len(api.Path) != 0 {
		tester.Fatalf("api is declared at depth 0 and also below core, so it is direct: %+v", api)
	}
	boot := find(tester, inventory, "org.springframework.boot", "spring-boot")
	if boot.Relationship != Transitive || strings.Join(boot.Path, " > ") != "org.springframework.boot:spring-boot-starter-web > org.springframework.boot:spring-boot-starter" {
		tester.Fatalf("boot: %+v", boot)
	}
}

func TestGradleTreeForcedVersionsAndOddLines(tester *testing.T) {
	inventory, err := Parse(KindGradleTree, "deps.txt", []byte(forcedTree))
	if err != nil {
		tester.Fatal(err)
	}
	core := find(tester, inventory, "org.apache.logging.log4j", "log4j-core")
	if core.Relationship != Transitive || core.Requested != "2.25.4" || core.Resolved != "2.14.1" || core.Reason == "" ||
		strings.Join(core.Path, " > ") != "org.springframework.boot:spring-boot-starter-log4j2" {
		tester.Fatalf("core: %+v", core)
	}
	if !strings.Contains(core.Reason, "2.25.4 -> 2.14.1") {
		tester.Fatalf("reason must show the change: %q", core.Reason)
	}
	if project := inventory.Find("", "project :module-common"); len(project) != 1 || project[0].Relationship != Direct {
		tester.Fatalf("project dependency: %+v", project)
	}
	if strict := find(tester, inventory, "org.example", "strict"); strict.Resolved != "1.2" || strict.Requested != "{strictly 1.2}" {
		tester.Fatalf("strict: %+v", strict)
	}
	if managed := find(tester, inventory, "org.example", "managed"); managed.Resolved != "3.0" || managed.Requested != "" {
		tester.Fatalf("managed: %+v", managed)
	}
	if len(inventory.Find("org.example", "constrained")) != 0 {
		tester.Fatal("a (c) constraint line is not a dependency of the classpath")
	}
	if broken := find(tester, inventory, "org.example", "broken"); broken.Resolved != "" {
		tester.Fatalf("broken: %+v", broken)
	}
	if !strings.Contains(strings.Join(inventory.Warnings, "\n"), "org.example:broken") {
		tester.Fatalf("a FAILED line must warn: %v", inventory.Warnings)
	}
}

func TestGradleInsightReasonsMergeIntoTree(tester *testing.T) {
	insight, err := Parse(KindGradleInsight, "insight.txt", []byte(forcedInsight))
	if err != nil {
		tester.Fatal(err)
	}
	core := find(tester, insight, "org.apache.logging.log4j", "log4j-core")
	for _, want := range []string{"forced", "by constraint", "selected by rule"} {
		if !strings.Contains(strings.ToLower(core.Reason), want) {
			tester.Fatalf("reason %q lacks %q", core.Reason, want)
		}
	}
	if core.Resolved != "2.14.1" || core.Requested != "2.25.4" || core.Relationship != Transitive {
		tester.Fatalf("insight: %+v", core)
	}
	tree, _ := Parse(KindGradleTree, "deps.txt", []byte(forcedTree))
	merged := Merge(tree, insight)
	got := find(tester, merged, "org.apache.logging.log4j", "log4j-core")
	if !strings.Contains(got.Reason, "Forced") || got.Source != "deps.txt,insight.txt" || got.Requested != "2.25.4" {
		tester.Fatalf("merged: %+v", got)
	}
}

func TestLockfile(tester *testing.T) {
	inventory, err := Parse(KindGradleLockfile, "gradle.lockfile", []byte("# This is a Gradle generated file\norg.apache.logging.log4j:log4j-core:2.14.1=compileClasspath,runtimeClasspath\nempty=annotationProcessor\n"))
	if err != nil {
		tester.Fatal(err)
	}
	core := find(tester, inventory, "org.apache.logging.log4j", "log4j-core")
	if core.Evidence != Locked || core.Resolved != "2.14.1" || core.Scope != "compileClasspath,runtimeClasspath" || core.Relationship != Unknown {
		tester.Fatalf("lock: %+v", core)
	}
	if len(inventory.Entries) != 1 {
		tester.Fatalf("empty= is not a dependency: %+v", inventory.Entries)
	}
}

func TestMavenTree(tester *testing.T) {
	text := `[INFO] Scanning for projects...
[INFO] --- maven-dependency-plugin:3.6.0:tree (default-cli) @ app ---
[INFO] com.example:app:jar:1.0
[INFO] +- org.springframework.boot:spring-boot-starter-log4j2:jar:3.2.0:compile
[INFO] |  \- org.apache.logging.log4j:log4j-core:jar:2.14.1:compile (version managed from 2.20.0)
[INFO] +- (org.apache.logging.log4j:log4j-api:jar:2.20.0:compile - omitted for conflict with 2.14.1)
[INFO] \- io.netty:netty-transport-native-epoll:jar:linux-x86_64:4.1.100:runtime
[INFO] BUILD SUCCESS
[INFO] Total time:  1.2 s
`
	inventory, err := Parse(KindMavenTree, "tree.txt", []byte(text))
	if err != nil {
		tester.Fatal(err)
	}
	core := find(tester, inventory, "org.apache.logging.log4j", "log4j-core")
	if core.Relationship != Transitive || core.Resolved != "2.14.1" || core.Requested != "2.20.0" || core.Scope != "compile" ||
		strings.Join(core.Path, " > ") != "com.example:app > org.springframework.boot:spring-boot-starter-log4j2" {
		tester.Fatalf("maven core: %+v", core)
	}
	if netty := find(tester, inventory, "io.netty", "netty-transport-native-epoll"); netty.Resolved != "4.1.100" || netty.Scope != "runtime" || netty.Relationship != Direct {
		tester.Fatalf("classifier: %+v", netty)
	}
	if len(inventory.Find("org.apache.logging.log4j", "log4j-api")) != 0 {
		tester.Fatal("an omitted node is not part of the resolved tree")
	}
}

func TestStaticGradleIsDeclaredNeverResolved(tester *testing.T) {
	build := `plugins { id 'java' }
ext { log4j = '2.14.1' }
dependencies {
    implementation 'org.apache.logging.log4j:log4j-core:2.14.1'
    implementation("org.apache.logging.log4j:log4j-api:${log4j}")
    runtimeOnly group: 'org.example', name: 'mapped', version: '1.1'
    implementation 'org.example:managed'
}
configurations.all {
    resolutionStrategy {
        force 'org.apache.logging.log4j:log4j-slf4j-impl:2.14.1'
    }
}
`
	inventory, err := Parse(KindStaticBuild, "build.gradle", []byte(build))
	if err != nil {
		tester.Fatal(err)
	}
	for _, entry := range inventory.Entries {
		if entry.Evidence != Declared || entry.Resolved != "" {
			tester.Fatalf("static entries are declared and carry no resolved version: %+v", entry)
		}
	}
	core := find(tester, inventory, "org.apache.logging.log4j", "log4j-core")
	if core.Requested != "2.14.1" || core.Scope != "implementation" || core.Relationship != Direct {
		tester.Fatalf("core: %+v", core)
	}
	if api := find(tester, inventory, "org.apache.logging.log4j", "log4j-api"); api.Requested != "${log4j}" {
		tester.Fatalf("variable version stays text: %+v", api)
	}
	if mapped := find(tester, inventory, "org.example", "mapped"); mapped.Requested != "1.1" || mapped.Scope != "runtimeOnly" {
		tester.Fatalf("map notation: %+v", mapped)
	}
	forced := find(tester, inventory, "org.apache.logging.log4j", "log4j-slf4j-impl")
	if forced.Relationship != Unknown || !strings.Contains(forced.Reason, "force") {
		tester.Fatalf("forced: %+v", forced)
	}
	warnings := strings.ToLower(strings.Join(inventory.Warnings, "\n"))
	if !strings.Contains(warnings, "resolutionstrategy") || !strings.Contains(warnings, "resolved version is unknown") {
		tester.Fatalf("a build file that overrides versions must warn: %v", inventory.Warnings)
	}
}

func TestStaticPom(tester *testing.T) {
	pom := `<project>
  <properties><log4j.version>2.14.1</log4j.version></properties>
  <dependencyManagement><dependencies>
    <dependency><groupId>org.managed</groupId><artifactId>bom-item</artifactId><version>9</version></dependency>
  </dependencies></dependencyManagement>
  <dependencies>
    <dependency><groupId>org.apache.logging.log4j</groupId><artifactId>log4j-core</artifactId><version>${log4j.version}</version></dependency>
    <dependency><groupId>junit</groupId><artifactId>junit</artifactId><version>${missing}</version><scope>test</scope></dependency>
  </dependencies>
  <build><plugins><plugin><dependencies>
    <dependency><groupId>plugin.only</groupId><artifactId>x</artifactId><version>1</version></dependency>
  </dependencies></plugin></plugins></build>
</project>`
	inventory, err := Parse(KindStaticBuild, "pom.xml", []byte(pom))
	if err != nil {
		tester.Fatal(err)
	}
	core := find(tester, inventory, "org.apache.logging.log4j", "log4j-core")
	if core.Requested != "2.14.1" || core.Evidence != Declared || core.Resolved != "" || core.Relationship != Direct {
		tester.Fatalf("pom core: %+v", core)
	}
	if junit := find(tester, inventory, "junit", "junit"); junit.Requested != "${missing}" || junit.Scope != "test" {
		tester.Fatalf("junit: %+v", junit)
	}
	if managed := find(tester, inventory, "org.managed", "bom-item"); managed.Relationship != Unknown || managed.Scope != "dependencyManagement" {
		tester.Fatalf("managed: %+v", managed)
	}
	if len(inventory.Find("plugin.only", "x")) != 0 {
		tester.Fatal("plugin dependencies are not project dependencies")
	}
}

func TestDeterministicJSONAndLimits(tester *testing.T) {
	first, _ := Parse(KindGradleTree, "a.txt", []byte(forcedTree))
	second, _ := Parse(KindGradleTree, "a.txt", []byte(forcedTree))
	a, _ := json.Marshal(first)
	b, _ := json.Marshal(second)
	if string(a) != string(b) {
		tester.Fatal("inventory JSON must be deterministic")
	}
	for _, key := range []string{`"group"`, `"artifact"`, `"requested_version"`, `"resolved_version"`, `"scope"`, `"relationship"`, `"path"`, `"selection_reason"`, `"source"`, `"evidence"`} {
		if !strings.Contains(string(a), key) {
			tester.Fatalf("JSON lacks %s: %s", key, a)
		}
	}
	if _, err := Parse(KindGradleTree, "big", make([]byte, MaxInputBytes+1)); err == nil {
		tester.Fatal("oversized input accepted")
	}
	if _, err := Parse(Kind("nonsense"), "x", nil); err == nil {
		tester.Fatal("unknown kind accepted")
	}
	if _, err := ReadFile(tester.TempDir(), ""); err == nil {
		tester.Fatal("a directory is not a dependency file")
	}
}

func TestDetectKind(tester *testing.T) {
	for _, row := range []struct {
		name, text string
		want       Kind
	}{
		{"gradle.lockfile", "", KindGradleLockfile}, {"pom.xml", "<project/>", KindStaticBuild}, {"build.gradle.kts", "", KindStaticBuild},
		{"out.txt", "[INFO] +- a:b:jar:1:compile\n", KindMavenTree}, {"out.txt", forcedInsight, KindGradleInsight}, {"out.txt", directTree, KindGradleTree},
	} {
		if got := DetectKind(row.name, []byte(row.text)); got != row.want {
			tester.Errorf("DetectKind(%q) = %q, want %q", row.name, got, row.want)
		}
	}
}
