package c

import "strings"

// cppExtensions are the file extensions c2cpg parses as C++ (FileDefaults).
var cppExtensions = []string{".cc", ".cxx", ".cpp", ".cp", ".ccm", ".cxxm", ".c++m", ".hpp", ".hh", ".hp", ".hxx", ".h++", ".tcc"}

// IsCpp reports whether the file is parsed with the C++ grammar. A ".h" header is
// ambiguous; lowerFile settles it by parsing both ways.
func IsCpp(filename string) bool {
	lower := strings.ToLower(filename)
	for _, extension := range cppExtensions {
		if strings.HasSuffix(lower, extension) {
			return true
		}
	}
	return false
}
