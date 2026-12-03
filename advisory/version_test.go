package advisory

import "testing"

// The orderings below are written from the documented Maven version order:
// qualifiers alpha < beta < milestone < rc (= cr) < snapshot < "" (= ga, final, release) < sp,
// unknown qualifiers sort after sp, and numbers beat strings.
func TestCompareVersionsTotalOrder(tester *testing.T) {
	ordered := []string{
		"1-alpha2snapshot", "1-alpha2", "1-alpha-123", "1-beta-2", "1-beta123", "1-m2", "1-m11", "1-rc", "1-cr2", "1-rc123",
		"1-SNAPSHOT", "1", "1-sp", "1-sp2", "1-sp123", "1-abc", "1-def", "1-pom-1", "1-1-snapshot", "1-1", "1-2", "1-123",
	}
	for i := 0; i+1 < len(ordered); i++ {
		if CompareVersions(ordered[i], ordered[i+1]) >= 0 || CompareVersions(ordered[i+1], ordered[i]) <= 0 {
			tester.Errorf("%s should sort before %s", ordered[i], ordered[i+1])
		}
	}
}

func TestCompareVersionsTable(tester *testing.T) {
	for _, row := range []struct {
		left, right string
		want        int
	}{
		{"1", "2", -1}, {"1.0", "1", 0}, {"1.0.0", "1", 0}, {"1.0", "1.0.1", -1}, {"1.9", "1.10", -1}, {"1.0", "1.1", -1},
		{"1.0-alpha-1", "1.0-beta-1", -1}, {"1.0-alpha10", "1.0-alpha2", 1},
		{"1.0-ga", "1.0", 0}, {"1.0-final", "1.0", 0}, {"1.0.Final", "1.0", 0}, {"2.0.0.Final", "2", 0}, {"1.0-release", "1", 0}, {"1.0-FINAL", "1.0", 0},
		{"1.0-cr1", "1.0-rc1", 0}, {"1-a1", "1-alpha-1", 0}, {"1-b2", "1-beta-2", 0}, {"1-m3", "1-milestone-3", 0},
		{"1.0-SNAPSHOT", "1.0", -1}, {"1.0-sp1", "1.0", 1}, {"1.0-rc1", "1.0-SNAPSHOT", -1},
		{"2.0-beta9", "2.0", -1}, {"2.0-beta9", "2.0-rc1", -1}, {"2.0-beta9", "2.3.1", -1}, {"2.0-beta9", "2.0-beta2", 1},
		{"2.14.1", "2.15.0", -1}, {"2.15.0", "2.17.0", -1}, {"2.12.2", "2.13.0", -1}, {"2.3.1", "2.4", -1}, {"2.4", "2.4.0", 0},
		{"2.0-beta9", "2.0-beta10", -1}, {"1.0-foo", "1.0", 1}, {"1.0.1-alpha", "1.0", 1},
		{"1.2.3", "1.2.3", 0}, {"10", "9", 1}, {"0001", "1", 0}, {"1.0-1", "1.0", 1},
	} {
		if got := CompareVersions(row.left, row.right); got != row.want {
			tester.Errorf("CompareVersions(%q, %q) = %d, want %d", row.left, row.right, got, row.want)
		}
		if got := CompareVersions(row.right, row.left); got != -row.want {
			tester.Errorf("CompareVersions(%q, %q) = %d, want %d", row.right, row.left, got, -row.want)
		}
	}
}
