// Package jarindex lists the classes and methods of a jar without a JVM: archive/zip plus a
// small class-file parser (constant pool and method_info). It never loads or runs a class.
package jarindex

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

var ErrJarNotFound = errors.New("jar not found")

type Limits struct {
	MaxEntries    int
	MaxEntryBytes int64
	MaxTotalBytes int64
}

// DefaultLimits bound a jar read: entry count, one class file, and the declared total.
var DefaultLimits = Limits{MaxEntries: 200000, MaxEntryBytes: 16 << 20, MaxTotalBytes: 1 << 30}

// MaxJarBytes bounds the jar file itself.
const MaxJarBytes = 1 << 30

type Method struct {
	Name       string `json:"name"`
	Descriptor string `json:"descriptor"`
}

type Class struct {
	Name    string   `json:"name"`
	Methods []Method `json:"methods"`
}

type Index struct {
	Classes  []Class  `json:"classes"`
	Warnings []string `json:"warnings"`
}

func (index Index) find(class string) (Class, bool) {
	position := sort.Search(len(index.Classes), func(i int) bool { return index.Classes[i].Name >= class })
	if position < len(index.Classes) && index.Classes[position].Name == class {
		return index.Classes[position], true
	}
	return Class{}, false
}

func (index Index) HasClass(class string) bool {
	_, ok := index.find(class)
	return ok
}

func (index Index) HasMethod(class, method string) bool {
	found, ok := index.find(class)
	if !ok {
		return false
	}
	for _, candidate := range found.Methods {
		if candidate.Name == method {
			return true
		}
	}
	return false
}

// ReadJar indexes the jar at path.
func ReadJar(path string) (Index, error) {
	info, err := os.Stat(path)
	if err != nil {
		return Index{}, err
	}
	if !info.Mode().IsRegular() || info.Size() > MaxJarBytes {
		return Index{}, fmt.Errorf("jarindex: %s is not a regular file of at most %d bytes", path, int64(MaxJarBytes))
	}
	file, err := os.Open(path)
	if err != nil {
		return Index{}, err
	}
	defer file.Close()
	return readArchive(file, info.Size(), DefaultLimits)
}

func ReadBytes(data []byte) (Index, error) { return readBytes(data, DefaultLimits) }

func readBytes(data []byte, limits Limits) (Index, error) {
	return readArchive(bytes.NewReader(data), int64(len(data)), limits)
}

func unsafeName(name string) bool {
	if name == "" || strings.ContainsAny(name, "\x00\\") || strings.HasPrefix(name, "/") {
		return true
	}
	for _, segment := range strings.Split(name, "/") {
		if segment == ".." {
			return true
		}
	}
	return false
}

func readArchive(source io.ReaderAt, size int64, limits Limits) (Index, error) {
	reader, err := zip.NewReader(source, size)
	if err != nil {
		return Index{}, fmt.Errorf("jarindex: %w", err)
	}
	if len(reader.File) > limits.MaxEntries {
		return Index{}, fmt.Errorf("jarindex: too many entries (%d, limit %d)", len(reader.File), limits.MaxEntries)
	}
	var declared uint64
	for _, entry := range reader.File {
		if unsafeName(entry.Name) {
			return Index{}, fmt.Errorf("jarindex: unsafe entry name %q", entry.Name)
		}
		declared += entry.UncompressedSize64
		if declared > uint64(limits.MaxTotalBytes) {
			return Index{}, fmt.Errorf("jarindex: total size exceeds %d bytes", limits.MaxTotalBytes)
		}
	}
	index := Index{Classes: []Class{}, Warnings: []string{}}
	var read int64
	for _, entry := range reader.File {
		if !strings.HasSuffix(entry.Name, ".class") || strings.HasPrefix(entry.Name, "META-INF/") {
			continue
		}
		if entry.UncompressedSize64 > uint64(limits.MaxEntryBytes) {
			return Index{}, fmt.Errorf("jarindex: entry size of %s exceeds %d bytes", entry.Name, limits.MaxEntryBytes)
		}
		opened, err := entry.Open()
		if err != nil {
			return Index{}, fmt.Errorf("jarindex: %s: %w", entry.Name, err)
		}
		data, err := io.ReadAll(io.LimitReader(opened, limits.MaxEntryBytes+1))
		opened.Close()
		if err != nil {
			return Index{}, fmt.Errorf("jarindex: %s: %w", entry.Name, err)
		}
		read += int64(len(data))
		if int64(len(data)) > limits.MaxEntryBytes {
			return Index{}, fmt.Errorf("jarindex: entry size of %s exceeds %d bytes", entry.Name, limits.MaxEntryBytes)
		}
		if read > limits.MaxTotalBytes {
			return Index{}, fmt.Errorf("jarindex: total size exceeds %d bytes", limits.MaxTotalBytes)
		}
		class, err := ParseClass(data)
		if err != nil {
			index.Warnings = append(index.Warnings, fmt.Sprintf("%s: %v", entry.Name, err))
			continue
		}
		index.Classes = append(index.Classes, class)
	}
	sort.SliceStable(index.Classes, func(i, j int) bool { return index.Classes[i].Name < index.Classes[j].Name })
	sort.Strings(index.Warnings)
	return index, nil
}

type classReader struct {
	data []byte
	at   int
	err  error
}

func (r *classReader) take(count int) []byte {
	if r.err != nil {
		return nil
	}
	if count < 0 || r.at+count > len(r.data) {
		r.err = errors.New("truncated class file")
		return nil
	}
	out := r.data[r.at : r.at+count]
	r.at += count
	return out
}

func (r *classReader) u2() int {
	b := r.take(2)
	if b == nil {
		return 0
	}
	return int(b[0])<<8 | int(b[1])
}

func (r *classReader) u4() int {
	b := r.take(4)
	if b == nil {
		return 0
	}
	return int(b[0])<<24 | int(b[1])<<16 | int(b[2])<<8 | int(b[3])
}

// ParseClass reads the class name and the method names/descriptors of one class file.
func ParseClass(data []byte) (Class, error) {
	r := &classReader{data: data}
	if magic := r.take(4); magic == nil || !bytes.Equal(magic, []byte{0xCA, 0xFE, 0xBA, 0xBE}) {
		return Class{}, errors.New("not a class file")
	}
	r.take(4) // minor, major
	count := r.u2()
	utf8 := make([]string, count)
	classNames := make([]int, count)
	for slot := 1; slot < count && r.err == nil; slot++ {
		tag := r.take(1)
		if tag == nil {
			break
		}
		switch tag[0] {
		case 1:
			utf8[slot] = string(r.take(r.u2()))
		case 7:
			classNames[slot] = r.u2()
		case 8, 16, 19, 20:
			r.take(2)
		case 3, 4, 9, 10, 11, 12, 17, 18:
			r.take(4)
		case 15:
			r.take(3)
		case 5, 6:
			r.take(8)
			slot++
		default:
			return Class{}, fmt.Errorf("unknown constant-pool tag %d", tag[0])
		}
	}
	r.u2() // access flags
	this := r.u2()
	r.u2() // super class
	r.take(2 * r.u2())
	skipAttributes := func() {
		for n := r.u2(); n > 0 && r.err == nil; n-- {
			r.u2()
			r.take(r.u4())
		}
	}
	for n := r.u2(); n > 0 && r.err == nil; n-- {
		r.take(6)
		skipAttributes()
	}
	var methods []Method
	for n := r.u2(); n > 0 && r.err == nil; n-- {
		r.u2()
		name, descriptor := r.u2(), r.u2()
		skipAttributes()
		if r.err == nil && name < count && descriptor < count {
			methods = append(methods, Method{Name: utf8[name], Descriptor: utf8[descriptor]})
		}
	}
	if r.err != nil {
		return Class{}, r.err
	}
	if this <= 0 || this >= count || classNames[this] <= 0 || classNames[this] >= count {
		return Class{}, errors.New("bad this_class index")
	}
	sort.SliceStable(methods, func(i, j int) bool {
		if methods[i].Name != methods[j].Name {
			return methods[i].Name < methods[j].Name
		}
		return methods[i].Descriptor < methods[j].Descriptor
	})
	if methods == nil {
		methods = []Method{}
	}
	return Class{Name: strings.ReplaceAll(utf8[classNames[this]], "/", "."), Methods: methods}, nil
}

func validComponent(value string) bool {
	return value != "" && value != "." && value != ".." && !strings.ContainsAny(value, "/\\\x00")
}

// FindJar looks for group:artifact:version under the roots, read-only, in Gradle's cache layout
// (modules-2/files-2.1/group/artifact/version/<hash>/artifact-version.jar) and Maven's
// (group/path/artifact/version/artifact-version.jar). A miss returns ErrJarNotFound.
func FindJar(roots []string, group, artifact, version string) (string, error) {
	groupPath := strings.Split(group, ".")
	for _, segment := range groupPath {
		if !validComponent(segment) {
			return "", fmt.Errorf("jarindex: invalid group %q", group)
		}
	}
	if !validComponent(artifact) || !validComponent(version) {
		return "", fmt.Errorf("jarindex: invalid coordinate %s:%s", artifact, version)
	}
	file := artifact + "-" + version + ".jar"
	isFile := func(path string) bool {
		info, err := os.Stat(path)
		return err == nil && info.Mode().IsRegular()
	}
	for _, root := range roots {
		for _, base := range []string{
			filepath.Join(root, "caches", "modules-2", "files-2.1"), filepath.Join(root, "modules-2", "files-2.1"), root,
		} {
			versionDir := filepath.Join(base, group, artifact, version)
			entries, _ := os.ReadDir(versionDir)
			names := make([]string, 0, len(entries))
			for _, entry := range entries {
				if entry.IsDir() {
					names = append(names, entry.Name())
				}
			}
			sort.Strings(names)
			for _, name := range names {
				if candidate := filepath.Join(versionDir, name, file); isFile(candidate) {
					return candidate, nil
				}
			}
		}
		for _, base := range []string{filepath.Join(root, "repository"), root} {
			candidate := filepath.Join(append(append([]string{base}, groupPath...), artifact, version, file)...)
			if isFile(candidate) {
				return candidate, nil
			}
		}
	}
	return "", fmt.Errorf("%w: %s:%s:%s under %d root(s)", ErrJarNotFound, group, artifact, version, len(roots))
}
