package deps

import "testing"

func TestComparePyVersionsOrdersAsPEP440(tester *testing.T) {
	ascending := []string{
		"1.0.dev1", "1.0a1", "1.0a2.dev1", "1.0a2", "1.0b1", "1.0rc1", "1.0", "1.0+local", "1.0.post1.dev1", "1.0.post1", "1.0.1", "1.1", "2.0",
		"1!0.5",
	}
	for index := 0; index+1 < len(ascending); index++ {
		left, leftOK := parsePyVersion(ascending[index])
		right, rightOK := parsePyVersion(ascending[index+1])
		if !leftOK || !rightOK {
			tester.Fatalf("unparsable pair %q %q", ascending[index], ascending[index+1])
		}
		if comparePyVersions(left, right) >= 0 || comparePyVersions(right, left) <= 0 {
			tester.Errorf("%s should sort before %s", ascending[index], ascending[index+1])
		}
	}
}

func TestComparePyVersionsEqualSpellings(tester *testing.T) {
	for _, pair := range [][2]string{{"1.0", "1.0.0"}, {"1.0rc1", "1.0c1"}, {"1.0-1", "1.0.post1"}, {"V1.0", "1.0"}, {"1.0ALPHA1", "1.0a1"}} {
		left, _ := parsePyVersion(pair[0])
		right, _ := parsePyVersion(pair[1])
		if comparePyVersions(left, right) != 0 {
			tester.Errorf("%s and %s should be equal", pair[0], pair[1])
		}
	}
}

func TestParsePyVersionRejectsGarbage(tester *testing.T) {
	for _, text := range []string{"", "latest", "1.x", "1..0", "abc1"} {
		if _, ok := parsePyVersion(text); ok {
			tester.Errorf("%q should not parse", text)
		}
	}
}

func TestSpecifierMatching(tester *testing.T) {
	cases := []struct {
		spec, version string
		want          bool
	}{
		{"", "1.0", true},
		{">=1.2,<2", "1.2", true},
		{">=1.2,<2", "2.0", false},
		{">=1.2,<2", "2.0rc1", false},
		{"(>=1.2)", "1.3", true},
		{"==1.0", "1.0.0", true},
		{"==1.0", "1.0.1", false},
		{"==1.0", "1.0+local", true},
		{"==1.0+local", "1.0", false},
		{"==1.*", "1.9", true},
		{"==1.*", "2.0", false},
		{"!=1.5.*", "1.5.2", false},
		{"!=1.5.*", "1.6", true},
		{"~=1.4.2", "1.4.9", true},
		{"~=1.4.2", "1.5.0", false},
		{"~=1.4.2", "1.4.1", false},
		{"~=1.4", "1.9", true},
		{"~=1.4", "2.0", false},
		{">1.7", "1.7.post1", false},
		{">1.7", "1.8", true},
		{">1.7.post1", "1.7.post2", true},
		{"<1.7", "1.7rc1", false},
		{"<1.7", "1.6", true},
		{"<=1.7", "1.7", true},
		{"===1.0", "1.0", true},
		{"===1.0", "1.0.0", false},
	}
	for _, test := range cases {
		specifier, err := parsePySpecifier(test.spec)
		if err != nil {
			tester.Errorf("parse %q: %v", test.spec, err)
			continue
		}
		version, ok := parsePyVersion(test.version)
		if !ok {
			tester.Fatalf("version %q does not parse", test.version)
		}
		if got := specifier.matches(version, test.version); got != test.want {
			tester.Errorf("%q matches %q = %v, want %v", test.spec, test.version, got, test.want)
		}
	}
}

func TestParsePySpecifierErrors(tester *testing.T) {
	for _, spec := range []string{"1.0", ">=", "=>1.0", "~=1", ">=banana"} {
		if _, err := parsePySpecifier(spec); err == nil {
			tester.Errorf("%q should be rejected", spec)
		}
	}
}

func TestNewestMatching(tester *testing.T) {
	candidates := []string{"1.0", "1.5", "2.0", "2.1b1", "1.10", "0.9"}
	cases := []struct {
		spec, want string
		found      bool
	}{
		{"", "2.0", true},
		{">=1,<2", "1.10", true},
		{"<1", "0.9", true},
		{">=2.0.1", "2.1b1", true},
		{">=2.1", "", false},
		{">=2.1b1", "2.1b1", true},
		{">=3", "", false},
	}
	for _, test := range cases {
		specifier, err := parsePySpecifier(test.spec)
		if err != nil {
			tester.Fatal(err)
		}
		got, ok := newestMatching(specifier, candidates)
		if ok != test.found || got != test.want {
			tester.Errorf("newest for %q = %q %v, want %q %v", test.spec, got, ok, test.want, test.found)
		}
	}
}

func TestNewestMatchingIgnoresUnparsableCandidates(tester *testing.T) {
	specifier, _ := parsePySpecifier("")
	got, ok := newestMatching(specifier, []string{"not-a-version", "1.2", "1.3"})
	if !ok || got != "1.3" {
		tester.Fatalf("got %q %v", got, ok)
	}
}
