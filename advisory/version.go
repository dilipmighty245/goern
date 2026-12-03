package advisory

import "strings"

// Maven version ordering (the ComparableVersion rules). A version is split at
// '.', '-' and at every digit/letter transition into numbers, qualifier strings
// and nested lists; trailing "null" items (0, "", empty list) are dropped.

type itemKind uint8

const (
	intItem itemKind = iota
	stringItem
	listItem
)

type item struct {
	kind            itemKind
	number          string // decimal digits without leading zeros ("0" is the null number)
	text            string // lower-case qualifier with aliases applied
	followedByDigit bool
	list            []*item
}

// maxVersionLength bounds the work of one comparison.
const maxVersionLength = 256

var qualifiers = []string{"alpha", "beta", "milestone", "rc", "snapshot", "", "sp"}

const releaseIndex = "5" // position of "" in qualifiers

func (i *item) isNull() bool {
	switch i.kind {
	case intItem:
		return i.number == "0"
	case stringItem:
		return i.text == ""
	}
	return len(i.list) == 0
}

func newInt(digits string) *item {
	digits = strings.TrimLeft(digits, "0")
	if digits == "" {
		digits = "0"
	}
	return &item{kind: intItem, number: digits}
}

func newString(text string, followedByDigit bool) *item {
	if followedByDigit && len(text) == 1 {
		switch text[0] {
		case 'a':
			text = "alpha"
		case 'b':
			text = "beta"
		case 'm':
			text = "milestone"
		}
	}
	switch text {
	case "ga", "final", "release":
		text = ""
	case "cr":
		text = "rc"
	}
	return &item{kind: stringItem, text: text, followedByDigit: followedByDigit}
}

func comparableQualifier(text string) string {
	for index, known := range qualifiers {
		if known == text {
			return string(rune('0' + index))
		}
	}
	return string(rune('0'+len(qualifiers))) + "-" + text
}

func (i *item) normalize() {
	for index := len(i.list) - 1; index >= 0; index-- {
		last := i.list[index]
		if last.isNull() {
			i.list = append(i.list[:index], i.list[index+1:]...)
		} else if last.kind != listItem {
			break
		}
	}
}

// compare orders i against other; other may be nil, which stands for "absent".
func (i *item) compare(other *item) int {
	switch i.kind {
	case intItem:
		if other == nil {
			if i.number == "0" {
				return 0
			}
			return 1
		}
		if other.kind == intItem {
			if len(i.number) != len(other.number) {
				if len(i.number) < len(other.number) {
					return -1
				}
				return 1
			}
			return strings.Compare(i.number, other.number)
		}
		return 1
	case stringItem:
		if other == nil {
			return strings.Compare(comparableQualifier(i.text), releaseIndex)
		}
		if other.kind == stringItem {
			return strings.Compare(comparableQualifier(i.text), comparableQualifier(other.text))
		}
		return -1
	}
	if other == nil {
		if len(i.list) == 0 {
			return 0
		}
		return i.list[0].compare(nil)
	}
	switch other.kind {
	case intItem:
		return -1
	case stringItem:
		return 1
	}
	for index := 0; index < len(i.list) || index < len(other.list); index++ {
		var left, right *item
		if index < len(i.list) {
			left = i.list[index]
		}
		if index < len(other.list) {
			right = other.list[index]
		}
		var result int
		switch {
		case left == nil && right == nil:
		case left == nil:
			result = -right.compare(left)
		default:
			result = left.compare(right)
		}
		if result != 0 {
			return result
		}
	}
	return 0
}

func parseVersion(version string) *item {
	if len(version) > maxVersionLength {
		version = version[:maxVersionLength]
	}
	version = strings.ToLower(version)
	root := &item{kind: listItem}
	current := root
	stack := []*item{root}
	isDigit := false
	start := 0
	parsePart := func(digit bool, text string, followed bool) *item {
		if digit {
			return newInt(text)
		}
		return newString(text, followed)
	}
	descend := func() {
		next := &item{kind: listItem}
		current.list = append(current.list, next)
		current = next
		stack = append(stack, next)
	}
	for index := 0; index < len(version); index++ {
		c := version[index]
		switch {
		case c == '.':
			if index == start {
				current.list = append(current.list, newInt("0"))
			} else {
				current.list = append(current.list, parsePart(isDigit, version[start:index], false))
			}
			start = index + 1
		case c == '-':
			if index == start {
				current.list = append(current.list, newInt("0"))
			} else {
				current.list = append(current.list, parsePart(isDigit, version[start:index], false))
			}
			start = index + 1
			descend()
		case c >= '0' && c <= '9':
			if !isDigit && index > start {
				current.list = append(current.list, newString(version[start:index], true))
				start = index
				descend()
			}
			isDigit = true
		default:
			if isDigit && index > start {
				current.list = append(current.list, newInt(version[start:index]))
				start = index
				descend()
			}
			isDigit = false
		}
	}
	if len(version) > start {
		current.list = append(current.list, parsePart(isDigit, version[start:], false))
	}
	for index := len(stack) - 1; index >= 0; index-- {
		stack[index].normalize()
	}
	return root
}

// CompareVersions orders two Maven versions: negative when left sorts first.
func CompareVersions(left, right string) int {
	return parseVersion(left).compare(parseVersion(right))
}
