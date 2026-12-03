package advisory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"goern/deps"
)

func loadFixture(tester *testing.T) []Advisory {
	tester.Helper()
	advisories, err := Load("testdata")
	if err != nil {
		tester.Fatal(err)
	}
	return advisories
}

func TestFixtureRanges(tester *testing.T) {
	advisories := loadFixture(tester)
	if len(advisories) != 1 || advisories[0].ID != "GHSA-jfh8-c2jp-5v3q" {
		tester.Fatalf("advisories: %+v", advisories)
	}
	cases := []struct {
		version  string
		affected bool
		rng      string
	}{
		{"2.14.1", true, "[2.13.0,2.15.0)"},
		{"2.0-beta9", true, "[2.0-beta9,2.3.1)"},
		{"2.3.0", true, "[2.0-beta9,2.3.1)"},
		{"2.4", true, "[2.4,2.12.2)"},
		{"2.12.1", true, "[2.4,2.12.2)"},
		{"2.15.0", false, ""},
		{"2.12.2", false, ""},
		{"2.3.1", false, ""},
		{"2.17.0", false, ""},
		{"2.0-beta8", false, ""},
		{"1.2.17", false, ""},
	}
	for _, c := range cases {
		match := Evaluate(advisories[0], "org.apache.logging.log4j", "log4j-core", c.version)
		if match.Affected != c.affected || match.Range != c.rng {
			tester.Errorf("%s: %+v want affected=%v range=%q", c.version, match, c.affected, c.rng)
		}
	}
	match := Evaluate(advisories[0], "org.apache.logging.log4j", "log4j-core", "2.14.1")
	if got := strings.Join(match.Fixed, ","); got != "2.3.1,2.12.2,2.15.0" {
		tester.Fatalf("fixed must be in version order: %s", got)
	}
	if other := Evaluate(advisories[0], "org.apache.logging.log4j", "log4j-api", "2.14.1"); other.Affected {
		tester.Fatal("a different artifact is not matched")
	}
}

func TestLastAffectedAndVersionsList(tester *testing.T) {
	record := Advisory{ID: "X-1", Affected: []Affected{{
		Package:  Package{Ecosystem: "Maven", Name: "g:a"},
		Ranges:   []Range{{Type: "ECOSYSTEM", Events: []Event{{Introduced: "0"}, {LastAffected: "1.5"}}}},
		Versions: []string{"3.0"},
	}}}
	for version, want := range map[string]bool{"0.1": true, "1.5": true, "1.5.1": false, "3.0": true, "2.0": false} {
		if got := Evaluate(record, "g", "a", version).Affected; got != want {
			tester.Errorf("%s: got %v want %v", version, got, want)
		}
	}
}

func TestMatchInventory(tester *testing.T) {
	advisories := loadFixture(tester)
	inventory := deps.Merge(deps.Inventory{Entries: []deps.Entry{
		{Group: "org.apache.logging.log4j", Artifact: "log4j-core", Resolved: "2.14.1", Evidence: deps.Resolved},
		{Group: "org.apache.logging.log4j", Artifact: "log4j-core", Requested: "2.17.0", Resolved: "2.17.0", Evidence: deps.Locked},
		{Group: "org.apache.logging.log4j", Artifact: "log4j-core", Requested: "2.14.1", Evidence: deps.Declared},
	}})
	findings := MatchInventory(advisories, "CVE-2021-44228", inventory.Entries)
	affected := 0
	for _, finding := range findings {
		if finding.Match.Affected {
			affected++
		}
	}
	if len(findings) != 3 || affected != 2 {
		tester.Fatalf("findings: %+v", findings)
	}
	// a declared entry has no resolved version; its requested version is judged but marked unresolved
	for _, finding := range findings {
		if finding.Entry.Evidence == deps.Declared && (finding.Version != "2.14.1" || finding.VersionSource != "requested") {
			tester.Fatalf("declared: %+v", finding)
		}
	}
	if none := MatchInventory(advisories, "CVE-0000-0000", inventory.Entries); len(none) != 0 {
		tester.Fatal("unknown id matches nothing")
	}
	if byID := MatchInventory(advisories, "ghsa-jfh8-c2jp-5v3q", inventory.Entries); len(byID) != 3 {
		tester.Fatalf("id match is case-insensitive: %d", len(byID))
	}
}

func TestLoadLimitsAndErrors(tester *testing.T) {
	dir := tester.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "bad.json"), []byte("{"), 0o600); err != nil {
		tester.Fatal(err)
	}
	if _, err := Load(dir); err == nil {
		tester.Fatal("invalid JSON must error")
	}
	if _, err := Load(filepath.Join(dir, "missing")); err == nil {
		tester.Fatal("missing path must error")
	}
	big := filepath.Join(tester.TempDir(), "big.json")
	if err := os.WriteFile(big, []byte(strings.Repeat(" ", MaxFileBytes+1)), 0o600); err != nil {
		tester.Fatal(err)
	}
	if _, err := Load(big); err == nil {
		tester.Fatal("oversized file must error")
	}
}
