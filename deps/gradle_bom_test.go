package deps

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestParseBom(tester *testing.T) {
	bom, err := ParseBom(" org.springframework.boot:spring-boot-dependencies:2.7.18 ")
	if err != nil || bom.Group != "org.springframework.boot" || bom.Artifact != "spring-boot-dependencies" || bom.Version != "2.7.18" || bom.Source != "" {
		tester.Fatalf("%+v %v", bom, err)
	}
	for _, bad := range []string{"", "a:b", "a:b:", ":b:1", "a:b:1:2", "a:b:${v}", "a b:c:1"} {
		if _, err := ParseBom(bad); err == nil {
			tester.Errorf("%q must be rejected", bad)
		}
	}
}

func TestDetectGradleBoms(tester *testing.T) {
	text := `plugins {
    id 'org.springframework.boot' version '2.1.0.RELEASE'
    id("org.springframework.boot") version "3.2.1"
}
buildscript { dependencies { classpath 'org.springframework.boot:spring-boot-gradle-plugin:2.0.0.RELEASE' } }
dependencies {
    implementation platform('com.example:bom:1.0')
    implementation(enforcedPlatform("com.example:strict-bom:2.0"))
    implementation platform(project(':other'))
}
dependencyManagement { imports { mavenBom 'io.cloud:cloud-bom:Hoxton.SR1' } }
`
	var got []string
	for _, bom := range detectGradleBoms(text, "build.gradle") {
		got = append(got, bom.Coordinate())
	}
	want := []string{
		"org.springframework.boot:spring-boot-dependencies:2.1.0.RELEASE",
		"org.springframework.boot:spring-boot-dependencies:3.2.1",
		"org.springframework.boot:spring-boot-dependencies:2.0.0.RELEASE",
		"com.example:bom:1.0",
		"com.example:strict-bom:2.0",
		"io.cloud:cloud-bom:Hoxton.SR1",
	}
	if !reflect.DeepEqual(got, want) {
		tester.Fatalf("got %v\nwant %v", got, want)
	}
}

func TestParsePomBoms(tester *testing.T) {
	boms := parsePomBoms([]byte(`<project>
  <parent><groupId>org.springframework.boot</groupId><artifactId>spring-boot-starter-parent</artifactId><version>${boot}</version></parent>
  <properties><boot>2.7.0</boot><cloud>2021.0.1</cloud></properties>
  <dependencyManagement><dependencies>
    <dependency><groupId>org.springframework.cloud</groupId><artifactId>spring-cloud-dependencies</artifactId><version>${cloud}</version><type>pom</type><scope>import</scope></dependency>
    <dependency><groupId>org.plain</groupId><artifactId>managed</artifactId><version>1.0</version>
      <exclusions><exclusion><groupId>org.skipped</groupId><artifactId>x</artifactId></exclusion></exclusions></dependency>
  </dependencies></dependencyManagement>
</project>`), "app/pom.xml")
	var got []string
	for _, bom := range boms {
		got = append(got, bom.Coordinate()+" @ "+bom.Source)
	}
	want := []string{
		"org.springframework.boot:spring-boot-dependencies:2.7.0 @ app/pom.xml",
		"org.springframework.cloud:spring-cloud-dependencies:2021.0.1 @ app/pom.xml",
	}
	if !reflect.DeepEqual(got, want) {
		tester.Fatalf("got %v\nwant %v", got, want)
	}
}

func TestApplicableBomsScopeAndOrder(tester *testing.T) {
	root := Bom{Group: "g", Artifact: "root", Version: "1", Source: "build.gradle"}
	module := Bom{Group: "g", Artifact: "module", Version: "1", Source: "svc/build.gradle"}
	other := Bom{Group: "g", Artifact: "other", Version: "1", Source: "lib/build.gradle"}
	user := Bom{Group: "g", Artifact: "user", Version: "1"}
	names := func(boms []Bom) []string {
		var out []string
		for _, bom := range boms {
			out = append(out, bom.Artifact)
		}
		return out
	}
	got := names(applicableBoms([]Bom{user}, []Bom{root, other, module, user}, "svc/build.gradle"))
	if want := []string{"user", "module", "root"}; !reflect.DeepEqual(got, want) {
		tester.Fatalf("got %v want %v", got, want)
	}
	if got := names(applicableBoms(nil, []Bom{root, module}, "svc/build.gradle,lib/build.gradle")); !reflect.DeepEqual(got, []string{"module", "root"}) {
		tester.Fatalf("merged sources: %v", got)
	}
	if got := names(applicableBoms(nil, []Bom{module}, "svcx/build.gradle")); len(got) != 0 {
		tester.Fatalf("a sibling directory with the same prefix must not match: %v", got)
	}
}

func TestSubstituteGradle(tester *testing.T) {
	variables := map[string]string{"a": "1", "chain": "${a}.2", "nested.name": "9"}
	cases := []struct{ in, out string }{
		{"x:y:${a}", "x:y:1"},
		{"x:y:$a", "x:y:1"},
		{"x:y:${chain}", "x:y:1.2"},
		{"x:y:${rootProject.ext.a}", "x:y:1"},
		{"x:y:${project.a}", "x:y:1"},
		{"x:y:$nested.name", "x:y:9"},
		{"x:y:${ext.a}-SNAPSHOT", "x:y:1-SNAPSHOT"},
	}
	for _, item := range cases {
		if got, missing := substituteGradle(item.in, variables); got != item.out || len(missing) != 0 {
			tester.Errorf("%q -> %q (missing %v), want %q", item.in, got, missing, item.out)
		}
	}
	got, missing := substituteGradle("x:${zeta}:${alpha}", variables)
	if got != "x:${zeta}:${alpha}" || !reflect.DeepEqual(missing, []string{"alpha", "zeta"}) {
		tester.Fatalf("%q %v", got, missing)
	}
	if _, missing := substituteGradle("x:y:${self}", map[string]string{"self": "${self}"}); len(missing) == 0 {
		tester.Fatal("a self reference must stay unresolved and terminate")
	}
}

func TestParseJavaProperties(tester *testing.T) {
	got := parseJavaProperties("# c\n! c\nplain=1.0\ncolon: 2.0\nspace 3.0\n  padded = 4.0 \nempty=\nnovalue\n")
	want := map[string]string{"plain": "1.0", "colon": "2.0", "space": "3.0", "padded": "4.0", "empty": "", "novalue": ""}
	delete(want, "novalue")
	delete(got, "novalue")
	if !reflect.DeepEqual(got, want) {
		tester.Fatalf("got %v want %v", got, want)
	}
}

func TestGradleVariablesPrecedence(tester *testing.T) {
	root := writeTree(tester, map[string]string{
		"settings.gradle":         "",
		"gradle.properties":       "shared=root-props\nonlyroot=1\nboth=props\n",
		"build.gradle":            "ext {\n    both = 'script'\n}\next.dotted = \"2\"\ndef local = '3'\nextra[\"bracket\"] = \"4\"\next.set(\"setter\", \"5\")\n",
		"svc/build.gradle":        "ext {\n    shared = 'module'\n}\n",
		"svc/gradle.properties":   "svcprop=6\n",
		"other/settings.gradle":   "",
		"other/gradle.properties": "unrelated=7\n",
	})
	variables := gradleVariables(filepath.Join(root, "svc", "build.gradle"))
	want := map[string]string{
		"shared": "module", "onlyroot": "1", "both": "script", "dotted": "2", "local": "3", "bracket": "4", "setter": "5", "svcprop": "6",
	}
	for name, value := range want {
		if variables[name] != value {
			tester.Errorf("%s = %q, want %q", name, variables[name], value)
		}
	}
	if _, found := variables["unrelated"]; found {
		tester.Error("a sibling project's properties must not leak")
	}
}

func TestStaticGradleReportsUndefinedVersionVariables(tester *testing.T) {
	root := writeTree(tester, map[string]string{
		"build.gradle": "dependencies {\n    implementation \"a:b:${unknownOne}\"\n    implementation \"c:d:$unknownTwo\"\n    implementation 'e:f:1.0'\n}\n",
	})
	data, err := os.ReadFile(filepath.Join(root, "build.gradle"))
	if err != nil || len(data) == 0 {
		tester.Fatal(err)
	}
	inventory, err := ReadFile(filepath.Join(root, "build.gradle"), KindStaticBuild)
	if err != nil {
		tester.Fatal(err)
	}
	text := strings.Join(inventory.Warnings, "\n")
	if !strings.Contains(text, "these versions are unknown: unknownOne, unknownTwo") {
		tester.Fatalf("warnings:\n%s", text)
	}
}

func TestMergeCarriesBoms(tester *testing.T) {
	bom := Bom{Group: "g", Artifact: "a", Version: "1", Source: "x/build.gradle"}
	merged := Merge(Inventory{Boms: []Bom{bom}}, Inventory{Boms: []Bom{bom, {Group: "g", Artifact: "a", Version: "0", Source: "build.gradle"}}})
	if len(merged.Boms) != 2 || merged.Boms[0].Source != "build.gradle" {
		tester.Fatalf("%+v", merged.Boms)
	}
}

func TestCleanMavenVersionAndDynamic(tester *testing.T) {
	if got := cleanMavenVersion("1.2.3:sources@jar"); got != "1.2.3" {
		tester.Fatal(got)
	}
	for _, version := range []string{"1.+", "[1.0,2.0)", "latest.release", "latest", "*", "${x}"} {
		if !dynamicVersion(version) {
			tester.Errorf("%q must be dynamic", version)
		}
	}
	if dynamicVersion("2.1.0.RELEASE") {
		tester.Error("a release is not dynamic")
	}
}
