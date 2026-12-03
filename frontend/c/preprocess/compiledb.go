package preprocess

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// CompilationDatabase holds the flags of a compile_commands.json, by absolute
// path of the compiled file.
type CompilationDatabase struct {
	files map[string]*FileFlags
}

type commandObject struct {
	Directory string   `json:"directory"`
	File      string   `json:"file"`
	Command   string   `json:"command"`
	Arguments []string `json:"arguments"`
}

// LoadCompilationDatabase reads a JSON compilation database
// (https://clang.llvm.org/docs/JSONCompilationDatabase.html). Only the
// preprocessor flags are used: -D, -U, -I, -iquote and -isystem, with or
// without a space before the operand. When a file occurs more than once the
// entries accumulate, as c2cpg merges them.
func LoadCompilationDatabase(path string) (*CompilationDatabase, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var commands []commandObject
	if err := json.Unmarshal(data, &commands); err != nil {
		return nil, fmt.Errorf("preprocess: %s: %w", path, err)
	}
	database := &CompilationDatabase{files: make(map[string]*FileFlags, len(commands))}
	for _, command := range commands {
		if command.File == "" {
			continue
		}
		directory := command.Directory
		if directory == "" {
			directory = filepath.Dir(path)
		}
		file := command.File
		if !filepath.IsAbs(file) {
			file = filepath.Join(directory, file)
		}
		file = filepath.Clean(file)
		arguments := command.Arguments
		if len(arguments) == 0 {
			arguments = splitCommand(command.Command)
		}
		flags := database.files[file]
		if flags == nil {
			flags = &FileFlags{}
			database.files[file] = flags
		}
		parseFlags(flags, arguments, directory)
	}
	return database, nil
}

// Lookup returns the flags of an absolute file path, or nil.
func (d *CompilationDatabase) Lookup(file string) *FileFlags {
	if d == nil {
		return nil
	}
	return d.files[filepath.Clean(file)]
}

// Len is the number of files in the database.
func (d *CompilationDatabase) Len() int {
	if d == nil {
		return 0
	}
	return len(d.files)
}

func parseFlags(flags *FileFlags, arguments []string, directory string) {
	operand := func(i int, prefix string) (string, int) {
		argument := arguments[i]
		if len(argument) > len(prefix) {
			return argument[len(prefix):], i
		}
		if i+1 < len(arguments) {
			return arguments[i+1], i + 1
		}
		return "", i
	}
	absolute := func(dir string) string {
		if filepath.IsAbs(dir) {
			return dir
		}
		return filepath.Join(directory, dir)
	}
	for i := 0; i < len(arguments); i++ {
		argument := arguments[i]
		switch {
		case strings.HasPrefix(argument, "-D"):
			var value string
			value, i = operand(i, "-D")
			flags.Defines = append(flags.Defines, ParseDefine(value))
		case strings.HasPrefix(argument, "-U"):
			var value string
			value, i = operand(i, "-U")
			if value != "" {
				flags.Undefs = append(flags.Undefs, value)
			}
		case strings.HasPrefix(argument, "-isystem"):
			var value string
			value, i = operand(i, "-isystem")
			flags.SystemDirs = append(flags.SystemDirs, absolute(value))
		case strings.HasPrefix(argument, "-iquote"):
			var value string
			value, i = operand(i, "-iquote")
			flags.QuoteDirs = append(flags.QuoteDirs, absolute(value))
		case strings.HasPrefix(argument, "-I"):
			var value string
			value, i = operand(i, "-I")
			if value != "" {
				flags.IncludeDirs = append(flags.IncludeDirs, absolute(value))
			}
		}
	}
}

// ParseDefine reads a command-line definition: NAME is NAME=1, NAME=VALUE has
// the value after the first "=", and NAME(a,b)=BODY defines a function-like
// macro. This is the meaning of -D for GCC and Clang.
func ParseDefine(text string) Define {
	name, value, found := strings.Cut(text, "=")
	if !found {
		value = "1"
	}
	return Define{Name: strings.TrimSpace(name), Value: value}
}

// splitCommand splits a shell command line into arguments, honoring single and
// double quotes and backslash escapes. It does not run a shell.
func splitCommand(command string) []string {
	var arguments []string
	var current strings.Builder
	inArgument := false
	var quote rune
	escaped := false
	for _, r := range command {
		switch {
		case escaped:
			current.WriteRune(r)
			escaped = false
		case r == '\\' && quote != '\'':
			escaped, inArgument = true, true
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				current.WriteRune(r)
			}
		case r == '"' || r == '\'':
			quote, inArgument = r, true
		case r == ' ' || r == '\t' || r == '\n':
			if inArgument {
				arguments = append(arguments, current.String())
				current.Reset()
				inArgument = false
			}
		default:
			current.WriteRune(r)
			inArgument = true
		}
	}
	if inArgument {
		arguments = append(arguments, current.String())
	}
	return arguments
}
