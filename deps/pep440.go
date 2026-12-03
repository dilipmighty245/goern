package deps

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// pyVersion is a PEP 440 version. Only what ordering and specifier matching need is kept.
type pyVersion struct {
	epoch   int
	release []int
	// preRank orders pre-releases: 1 alpha, 2 beta, 3 release candidate. 0 means no pre-release segment.
	preRank, preNumber int
	post               int
	hasPost            bool
	dev                int
	hasDev             bool
	local              string
}

var versionPattern = regexp.MustCompile(`(?i)^\s*v?(?:(\d+)!)?(\d+(?:\.\d+)*)` +
	`(?:[-_.]?(alpha|a|beta|b|preview|pre|c|rc)[-_.]?(\d+)?)?` +
	`(?:(?:-(\d+))|(?:[-_.]?(post|rev|r)[-_.]?(\d+)?))?` +
	`(?:[-_.]?(dev)[-_.]?(\d+)?)?` +
	`(?:\+([a-z0-9]+(?:[-_.][a-z0-9]+)*))?\s*$`)

// parsePyVersion reads a PEP 440 version, including the legacy spellings the specification normalises.
func parsePyVersion(text string) (pyVersion, bool) {
	match := versionPattern.FindStringSubmatch(text)
	if match == nil {
		return pyVersion{}, false
	}
	var version pyVersion
	version.epoch, _ = strconv.Atoi(match[1])
	for _, part := range strings.Split(match[2], ".") {
		number, err := strconv.Atoi(part)
		if err != nil {
			return pyVersion{}, false
		}
		version.release = append(version.release, number)
	}
	switch strings.ToLower(match[3]) {
	case "alpha", "a":
		version.preRank = 1
	case "beta", "b":
		version.preRank = 2
	case "c", "rc", "pre", "preview":
		version.preRank = 3
	}
	if version.preRank > 0 {
		version.preNumber, _ = strconv.Atoi(match[4])
	}
	switch {
	case match[5] != "":
		version.post, version.hasPost = atoiOrZero(match[5]), true
	case match[6] != "":
		version.post, version.hasPost = atoiOrZero(match[7]), true
	}
	if match[8] != "" {
		version.dev, version.hasDev = atoiOrZero(match[9]), true
	}
	version.local = strings.ToLower(strings.NewReplacer("-", ".", "_", ".").Replace(match[10]))
	return version, true
}

func atoiOrZero(text string) int {
	number, _ := strconv.Atoi(text)
	return number
}

func (version pyVersion) isPrerelease() bool { return version.preRank > 0 || version.hasDev }

// withoutLocal drops the local version label, which specifiers ignore unless they name one.
func (version pyVersion) withoutLocal() pyVersion {
	version.local = ""
	return version
}

func trimmedRelease(release []int) []int {
	end := len(release)
	for end > 1 && release[end-1] == 0 {
		end--
	}
	return release[:end]
}

func compareInts(left, right int) int {
	switch {
	case left < right:
		return -1
	case left > right:
		return 1
	}
	return 0
}

// compareRelease compares release segments, treating missing trailing segments as zero.
func compareRelease(left, right []int) int {
	left, right = trimmedRelease(left), trimmedRelease(right)
	for index := 0; index < max(len(left), len(right)); index++ {
		var leftPart, rightPart int
		if index < len(left) {
			leftPart = left[index]
		}
		if index < len(right) {
			rightPart = right[index]
		}
		if order := compareInts(leftPart, rightPart); order != 0 {
			return order
		}
	}
	return 0
}

// phase places the pre-release segment of a version: a development release of a final release sorts
// before its pre-releases, and a final release sorts after them.
func (version pyVersion) phase() (rank, number int) {
	switch {
	case version.preRank == 0 && !version.hasPost && version.hasDev:
		return -1, 0
	case version.preRank == 0:
		return 4, 0
	}
	return version.preRank, version.preNumber
}

func compareLocal(left, right string) int {
	switch {
	case left == right:
		return 0
	case left == "":
		return -1
	case right == "":
		return 1
	}
	leftParts, rightParts := strings.Split(left, "."), strings.Split(right, ".")
	for index := 0; index < max(len(leftParts), len(rightParts)); index++ {
		if index >= len(leftParts) {
			return -1
		}
		if index >= len(rightParts) {
			return 1
		}
		leftNumber, leftErr := strconv.Atoi(leftParts[index])
		rightNumber, rightErr := strconv.Atoi(rightParts[index])
		switch {
		case leftErr == nil && rightErr == nil:
			if order := compareInts(leftNumber, rightNumber); order != 0 {
				return order
			}
		case leftErr == nil:
			return 1
		case rightErr == nil:
			return -1
		default:
			if order := strings.Compare(leftParts[index], rightParts[index]); order != 0 {
				return order
			}
		}
	}
	return 0
}

// comparePyVersions orders two versions as PEP 440 does: -1, 0 or 1.
func comparePyVersions(left, right pyVersion) int {
	if order := compareInts(left.epoch, right.epoch); order != 0 {
		return order
	}
	if order := compareRelease(left.release, right.release); order != 0 {
		return order
	}
	leftRank, leftNumber := left.phase()
	rightRank, rightNumber := right.phase()
	if order := compareInts(leftRank, rightRank); order != 0 {
		return order
	}
	if order := compareInts(leftNumber, rightNumber); order != 0 {
		return order
	}
	if left.hasPost != right.hasPost {
		if left.hasPost {
			return 1
		}
		return -1
	}
	if order := compareInts(left.post, right.post); order != 0 {
		return order
	}
	if left.hasDev != right.hasDev {
		if left.hasDev {
			return -1
		}
		return 1
	}
	if order := compareInts(left.dev, right.dev); order != 0 {
		return order
	}
	return compareLocal(left.local, right.local)
}

// pyClause is one comparison of a specifier set, such as ">=1.2".
type pyClause struct {
	operator string
	text     string
	version  pyVersion
	// prefix is set for "==1.2.*" and "!=1.2.*".
	prefix bool
}

var clausePattern = regexp.MustCompile(`^(===|==|~=|!=|<=|>=|<|>)\s*(\S+)$`)

// pySpecifier is a comma separated specifier set. The zero value matches every version.
type pySpecifier struct{ clauses []pyClause }

// parsePySpecifier reads a specifier set such as ">=1.2,<2". An empty text matches everything.
func parsePySpecifier(text string) (pySpecifier, error) {
	var specifier pySpecifier
	text = strings.TrimSpace(strings.Trim(strings.TrimSpace(text), "()"))
	if text == "" {
		return specifier, nil
	}
	for _, part := range strings.Split(text, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		match := clausePattern.FindStringSubmatch(part)
		if match == nil {
			return pySpecifier{}, fmt.Errorf("unsupported version specifier %q", part)
		}
		clause := pyClause{operator: match[1], text: match[2]}
		if clause.operator != "===" {
			body := clause.text
			if (clause.operator == "==" || clause.operator == "!=") && strings.HasSuffix(body, ".*") {
				clause.prefix, body = true, strings.TrimSuffix(body, ".*")
			}
			version, ok := parsePyVersion(body)
			if !ok {
				return pySpecifier{}, fmt.Errorf("unsupported version %q in specifier %q", clause.text, part)
			}
			clause.version = version
			if clause.operator == "~=" && len(version.release) < 2 {
				return pySpecifier{}, fmt.Errorf("compatible release %q needs at least two segments", part)
			}
		}
		specifier.clauses = append(specifier.clauses, clause)
	}
	return specifier, nil
}

// mentionsPrerelease reports whether the set names a pre-release version, which lets pre-releases match.
func (specifier pySpecifier) mentionsPrerelease() bool {
	for _, clause := range specifier.clauses {
		if clause.operator != "===" && clause.version.isPrerelease() {
			return true
		}
	}
	return false
}

func releasePrefixMatches(candidate, prefix pyVersion) bool {
	if candidate.epoch != prefix.epoch {
		return false
	}
	for index, part := range prefix.release {
		var have int
		if index < len(candidate.release) {
			have = candidate.release[index]
		}
		if have != part {
			return false
		}
	}
	return true
}

func (clause pyClause) matches(candidate pyVersion, raw string) bool {
	if clause.operator == "===" {
		return strings.EqualFold(strings.TrimSpace(raw), clause.text)
	}
	if clause.version.local == "" {
		candidate = candidate.withoutLocal()
	}
	switch clause.operator {
	case "==":
		if clause.prefix {
			return releasePrefixMatches(candidate, clause.version)
		}
		return comparePyVersions(candidate, clause.version) == 0
	case "!=":
		if clause.prefix {
			return !releasePrefixMatches(candidate, clause.version)
		}
		return comparePyVersions(candidate, clause.version) != 0
	case ">=":
		return comparePyVersions(candidate, clause.version) >= 0
	case "<=":
		return comparePyVersions(candidate, clause.version) <= 0
	case ">":
		if comparePyVersions(candidate, clause.version) <= 0 {
			return false
		}
		// ">1.7" excludes 1.7.post1 and local versions of 1.7, unless the bound is itself a post release.
		sameRelease := compareRelease(candidate.release, clause.version.release) == 0 && candidate.epoch == clause.version.epoch
		return clause.version.hasPost || !candidate.hasPost || !sameRelease
	case "<":
		if comparePyVersions(candidate, clause.version) >= 0 {
			return false
		}
		// "<1.7" excludes 1.7rc1, unless the bound is itself a pre-release.
		sameRelease := compareRelease(candidate.release, clause.version.release) == 0 && candidate.epoch == clause.version.epoch
		return clause.version.isPrerelease() || !candidate.isPrerelease() || !sameRelease
	case "~=":
		if comparePyVersions(candidate, clause.version) < 0 {
			return false
		}
		prefix := clause.version
		prefix.release = prefix.release[:len(prefix.release)-1]
		return releasePrefixMatches(candidate, prefix)
	}
	return false
}

// matches reports whether a version satisfies every clause. raw is the version as the index spells it.
func (specifier pySpecifier) matches(candidate pyVersion, raw string) bool {
	for _, clause := range specifier.clauses {
		if !clause.matches(candidate, raw) {
			return false
		}
	}
	return true
}

// newestMatching returns the highest version among candidates that satisfies the specifier. Like pip it
// prefers final releases and falls back to pre-releases when no final release matches or the
// specifier names a pre-release itself.
func newestMatching(specifier pySpecifier, candidates []string) (string, bool) {
	allowPre := specifier.mentionsPrerelease()
	var bestFinal, bestPre string
	var finalVersion, preVersion pyVersion
	for _, raw := range candidates {
		version, ok := parsePyVersion(raw)
		if !ok || !specifier.matches(version, raw) {
			continue
		}
		if version.isPrerelease() {
			if bestPre == "" || comparePyVersions(version, preVersion) > 0 {
				bestPre, preVersion = raw, version
			}
			continue
		}
		if bestFinal == "" || comparePyVersions(version, finalVersion) > 0 {
			bestFinal, finalVersion = raw, version
		}
	}
	switch {
	case bestFinal != "" && !(allowPre && bestPre != "" && comparePyVersions(preVersion, finalVersion) > 0):
		return bestFinal, true
	case bestPre != "":
		return bestPre, true
	}
	return "", false
}
