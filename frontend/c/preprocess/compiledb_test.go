package preprocess

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestLoadCompilationDatabase(tester *testing.T) {
	root := tester.TempDir()
	path := filepath.Join(root, "compile_commands.json")
	content := `[
	  {"directory": "` + root + `/build", "file": "../src/a.c",
	   "command": "cc -DMODE=2 -D DEBUG -DNAME=\"a b\" -I../include -I /abs/inc -isystem sys -iquote q -UOLD -O2 -c ../src/a.c"},
	  {"directory": "` + root + `/build", "file": "` + root + `/src/b.c", "arguments": ["cc", "-DB_ONLY", "-Iinc"]},
	  {"directory": "` + root + `/build", "file": "../src/a.c", "arguments": ["cc", "-DSECOND"]}
	]`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		tester.Fatal(err)
	}
	database, err := LoadCompilationDatabase(path)
	if err != nil {
		tester.Fatal(err)
	}
	if database.Len() != 2 {
		tester.Fatalf("files: %d", database.Len())
	}
	a := database.Lookup(filepath.Join(root, "src", "a.c"))
	if a == nil {
		tester.Fatal("a.c missing")
	}
	wantDefines := []Define{{"MODE", "2"}, {"DEBUG", "1"}, {"NAME", "a b"}, {"SECOND", "1"}}
	if !reflect.DeepEqual(a.Defines, wantDefines) {
		tester.Fatalf("defines %v", a.Defines)
	}
	wantInclude := []string{filepath.Join(root, "include"), "/abs/inc"}
	if !reflect.DeepEqual(a.IncludeDirs, wantInclude) {
		tester.Fatalf("include dirs %v", a.IncludeDirs)
	}
	if !reflect.DeepEqual(a.SystemDirs, []string{filepath.Join(root, "build", "sys")}) || !reflect.DeepEqual(a.QuoteDirs, []string{filepath.Join(root, "build", "q")}) || !reflect.DeepEqual(a.Undefs, []string{"OLD"}) {
		tester.Fatalf("flags %+v", a)
	}
	b := database.Lookup(filepath.Join(root, "src", "b.c"))
	if b == nil || len(b.Defines) != 1 || b.IncludeDirs[0] != filepath.Join(root, "build", "inc") {
		tester.Fatalf("b.c %+v", b)
	}
	if database.Lookup(filepath.Join(root, "src", "none.c")) != nil {
		tester.Fatal("unexpected entry")
	}
}

func TestLoadCompilationDatabaseRejectsGarbage(tester *testing.T) {
	path := filepath.Join(tester.TempDir(), "c.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		tester.Fatal(err)
	}
	if _, err := LoadCompilationDatabase(path); err == nil {
		tester.Fatal("garbage accepted")
	}
	if _, err := LoadCompilationDatabase(filepath.Join(tester.TempDir(), "missing.json")); err == nil {
		tester.Fatal("missing file accepted")
	}
}

func TestSplitCommand(tester *testing.T) {
	got := splitCommand(`cc -DA="x y" 'a b' c\ d -I"dir with space" ""`)
	want := []string{"cc", "-DA=x y", "a b", "c d", "-Idir with space", ""}
	if !reflect.DeepEqual(got, want) {
		tester.Fatalf("got %q want %q", got, want)
	}
}

func TestParseSearchList(tester *testing.T) {
	output := "ignoring nonexistent directory \"/x\"\n#include \"...\" search starts here:\n#include <...> search starts here:\n /usr/local/include\n /usr/include\n /System/Library/Frameworks (framework directory)\nEnd of search list.\n"
	if got := parseSearchList(output); !reflect.DeepEqual(got, []string{"/usr/local/include", "/usr/include"}) {
		tester.Fatalf("got %v", got)
	}
	if parseSearchList("garbage") != nil {
		tester.Fatal("list from garbage")
	}
}
