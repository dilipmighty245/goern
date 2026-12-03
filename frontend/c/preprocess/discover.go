package preprocess

import (
	"bytes"
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// DiscoverSystemIncludes asks the C compiler for its system include directories,
// as c2cpg's --with-include-auto-discovery does: it runs "<compiler> -E -Wp,-v
// -xc /dev/null" and reads the search list from stderr. It returns nil, with the
// error, when no compiler can be run. The compiler is run without a shell and
// without reading any project file.
func DiscoverSystemIncludes(ctx context.Context, compiler string) ([]string, error) {
	if compiler == "" {
		compiler = "cc"
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, compiler, "-E", "-Wp,-v", "-xc", "/dev/null")
	var stderr bytes.Buffer
	command.Stderr = &stderr
	command.Stdout = nil
	if err := command.Run(); err != nil && stderr.Len() == 0 {
		return nil, err
	}
	return parseSearchList(stderr.String()), nil
}

// parseSearchList extracts the directories between "#include <...> search starts
// here:" and "End of search list." Framework directories are skipped.
func parseSearchList(output string) []string {
	var dirs []string
	inList := false
	for _, line := range strings.Split(output, "\n") {
		switch {
		case strings.HasPrefix(line, "#include <...> search starts here:"):
			inList = true
		case strings.HasPrefix(line, "End of search list."):
			return dirs
		case inList:
			line = strings.TrimSpace(line)
			if line == "" || strings.HasSuffix(line, "(framework directory)") {
				continue
			}
			dirs = append(dirs, filepath.Clean(line))
		}
	}
	return dirs
}
