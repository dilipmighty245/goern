package jarindex

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type classBuilder struct {
	pool  bytes.Buffer
	count uint16
}

func (builder *classBuilder) utf8(text string) uint16 {
	builder.count++
	builder.pool.WriteByte(1)
	binary.Write(&builder.pool, binary.BigEndian, uint16(len(text)))
	builder.pool.WriteString(text)
	return builder.count
}

func (builder *classBuilder) class(nameIndex uint16) uint16 {
	builder.count++
	builder.pool.WriteByte(7)
	binary.Write(&builder.pool, binary.BigEndian, nameIndex)
	return builder.count
}

// long takes two constant-pool slots; a parser that forgets that misreads every later index.
func (builder *classBuilder) long() {
	builder.count += 2
	builder.pool.WriteByte(5)
	builder.pool.Write(make([]byte, 8))
}

// buildClass assembles a class file: a field, an attribute on the class and the given methods
// (name, descriptor), each method carrying a Code-like attribute that must be skipped.
func buildClass(name string, methods ...[2]string) []byte {
	builder := &classBuilder{}
	builder.long()
	thisClass := builder.class(builder.utf8(name))
	superClass := builder.class(builder.utf8("java/lang/Object"))
	attribute := builder.utf8("SourceFile")
	fieldName, fieldDescriptor := builder.utf8("counter"), builder.utf8("I")
	type pair struct{ name, descriptor uint16 }
	var pairs []pair
	for _, method := range methods {
		pairs = append(pairs, pair{builder.utf8(method[0]), builder.utf8(method[1])})
	}
	var out bytes.Buffer
	write := func(values ...any) {
		for _, value := range values {
			binary.Write(&out, binary.BigEndian, value)
		}
	}
	write(uint32(0xCAFEBABE), uint16(0), uint16(52), builder.count+1)
	out.Write(builder.pool.Bytes())
	write(uint16(0x21), thisClass, superClass, uint16(0))
	write(uint16(1), uint16(0x2), fieldName, fieldDescriptor, uint16(0))
	write(uint16(len(pairs)))
	for _, method := range pairs {
		write(uint16(0x1), method.name, method.descriptor, uint16(1), attribute, uint32(3), []byte{1, 2, 3})
	}
	write(uint16(1), attribute, uint32(2), []byte{9, 9})
	return out.Bytes()
}

func buildJar(tester *testing.T, files map[string][]byte) []byte {
	tester.Helper()
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	for name, data := range files {
		entry, err := writer.Create(name)
		if err != nil {
			tester.Fatal(err)
		}
		entry.Write(data)
	}
	if err := writer.Close(); err != nil {
		tester.Fatal(err)
	}
	return buffer.Bytes()
}

func TestParseClassFromBytes(tester *testing.T) {
	class, err := ParseClass(buildClass("org/apache/logging/log4j/core/lookup/JndiLookup",
		[2]string{"<init>", "()V"}, [2]string{"lookup", "(Lorg/apache/logging/log4j/core/LogEvent;Ljava/lang/String;)Ljava/lang/String;"}))
	if err != nil {
		tester.Fatal(err)
	}
	if class.Name != "org.apache.logging.log4j.core.lookup.JndiLookup" || len(class.Methods) != 2 ||
		class.Methods[0].Name != "<init>" || class.Methods[1].Name != "lookup" ||
		class.Methods[1].Descriptor != "(Lorg/apache/logging/log4j/core/LogEvent;Ljava/lang/String;)Ljava/lang/String;" {
		tester.Fatalf("class: %+v", class)
	}
}

func TestParseClassRejectsGarbageAndTruncation(tester *testing.T) {
	good := buildClass("a/B", [2]string{"m", "()V"})
	for name, data := range map[string][]byte{
		"empty": nil, "magic": append([]byte{0, 0, 0, 0}, good[4:]...), "truncated": good[:len(good)/2],
		"bad tag": append(append([]byte{}, good[:10]...), 99),
	} {
		if _, err := ParseClass(data); err == nil {
			tester.Errorf("%s must error", name)
		}
	}
}

func TestReadJarListsClassesSorted(tester *testing.T) {
	data := buildJar(tester, map[string][]byte{
		"z/Last.class":         buildClass("z/Last", [2]string{"b", "()V"}, [2]string{"a", "()V"}),
		"a/First.class":        buildClass("a/First", [2]string{"run", "()V"}),
		"META-INF/MANIFEST.MF": []byte("Manifest-Version: 1.0\n"),
	})
	index, err := ReadBytes(data)
	if err != nil {
		tester.Fatal(err)
	}
	if len(index.Classes) != 2 || index.Classes[0].Name != "a.First" || index.Classes[1].Name != "z.Last" {
		tester.Fatalf("classes: %+v", index.Classes)
	}
	if index.Classes[1].Methods[0].Name != "a" {
		tester.Fatalf("methods sorted: %+v", index.Classes[1].Methods)
	}
	if !index.HasMethod("z.Last", "a") || index.HasMethod("z.Last", "missing") || index.HasMethod("none.Such", "a") {
		tester.Fatal("HasMethod")
	}
	if !index.HasClass("a.First") || index.HasClass("nope") {
		tester.Fatal("HasClass")
	}
}

func TestReadJarRejectsZipSlipAndLimits(tester *testing.T) {
	class := buildClass("a/B", [2]string{"m", "()V"})
	for _, name := range []string{"../evil.class", "a/../../evil.class", "/abs/evil.class", `..\evil.class`, "a/b\x00.class"} {
		if _, err := ReadBytes(buildJar(tester, map[string][]byte{name: class})); err == nil || !strings.Contains(err.Error(), "unsafe") {
			tester.Errorf("%q must be rejected as unsafe, got %v", name, err)
		}
	}
	many := map[string][]byte{}
	for i := 0; i < 5; i++ {
		many["p/C"+string(rune('a'+i))+".class"] = class
	}
	if _, err := readBytes(buildJar(tester, many), Limits{MaxEntries: 3, MaxEntryBytes: 1 << 20, MaxTotalBytes: 1 << 20}); err == nil || !strings.Contains(err.Error(), "entries") {
		tester.Errorf("entry limit: %v", err)
	}
	if _, err := readBytes(buildJar(tester, map[string][]byte{"p/C.class": class}), Limits{MaxEntries: 10, MaxEntryBytes: 8, MaxTotalBytes: 1 << 20}); err == nil || !strings.Contains(err.Error(), "entry size") {
		tester.Errorf("entry size limit: %v", err)
	}
	if _, err := readBytes(buildJar(tester, many), Limits{MaxEntries: 10, MaxEntryBytes: 1 << 20, MaxTotalBytes: int64(len(class)) * 2}); err == nil || !strings.Contains(err.Error(), "total size") {
		tester.Errorf("total size limit: %v", err)
	}
}

func TestFindJarLayoutsAndHonestNotFound(tester *testing.T) {
	root := tester.TempDir()
	gradleJar := filepath.Join(root, "modules-2", "files-2.1", "org.apache.logging.log4j", "log4j-core", "2.14.1", "abc123", "log4j-core-2.14.1.jar")
	mavenJar := filepath.Join(root, "org", "example", "lib", "1.0", "lib-1.0.jar")
	for _, path := range []string{gradleJar, mavenJar} {
		os.MkdirAll(filepath.Dir(path), 0o755)
		os.WriteFile(path, []byte("x"), 0o600)
	}
	if got, err := FindJar([]string{root}, "org.apache.logging.log4j", "log4j-core", "2.14.1"); err != nil || got != gradleJar {
		tester.Fatalf("gradle layout: %q %v", got, err)
	}
	if got, err := FindJar([]string{root}, "org.example", "lib", "1.0"); err != nil || got != mavenJar {
		tester.Fatalf("maven layout: %q %v", got, err)
	}
	if _, err := FindJar([]string{root}, "org.example", "lib", "9.9"); !errors.Is(err, ErrJarNotFound) || !strings.Contains(err.Error(), "jar not found") {
		tester.Fatalf("not found must say so: %v", err)
	}
	if _, err := FindJar([]string{root}, "../..", "lib", "1.0"); err == nil || errors.Is(err, ErrJarNotFound) {
		tester.Fatalf("path components are validated: %v", err)
	}
	if _, err := FindJar(nil, "g", "a", "1"); !errors.Is(err, ErrJarNotFound) {
		tester.Fatalf("no roots: %v", err)
	}
}
