package frontend

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"

	"goern/cpg/graph"
	"goern/cpg/schema"
)

type sourceFile struct {
	name        string
	reservation int64
	size        int64
	// retried is set once the file was lowered again with a larger allowance.
	retried bool
}

type fileJob struct {
	ordinal int
	file    sourceFile
}

type fileResult struct {
	fileJob
	diff  *DiffGraph
	pool  *sync.Pool
	bytes int64
	err   error
}

func (result *fileResult) release() {
	if result.diff != nil {
		result.diff.reset(0)
		result.pool.Put(result.diff)
		result.diff = nil
	}
}

// Parse reserves an allowance before issuing each file. Workers never wait for
// extra credits while holding parser resources. The bounded ordinal window and
// ordered commit prevent unbounded reorder storage and head-of-line deadlocks.
// Reservations bound staged work, not process RSS or the final graph itself.
//
// The reservation is an estimate from the file size, and some files stage far more than
// it predicts (an enum of a hundred constants is a few kilobytes of source and more than
// a megabyte of nodes). A file that overflows its allowance is not an error yet: once it
// is the next one to commit, the pipeline stops issuing, waits for the files in flight,
// shrinks the finished ones to what they actually staged and lowers the file again with
// all the budget left. Nothing of the first attempt is kept, so the graph is the same as
// with a sufficient allowance from the start. Only a file that does not fit even then
// fails the run.
func Parse(ctx context.Context, input string, options Options, language Frontend) (*graph.Graph, Report, error) {
	if options.MaxFileBytes == 0 {
		options.MaxFileBytes = DefaultMaxFileBytes
	}
	if options.MaxStagingBytes == 0 {
		options.MaxStagingBytes = DefaultStagingBytes
	}
	if options.Workers == 0 {
		options.Workers = runtime.GOMAXPROCS(0)
	}
	if options.MaxInFlight == 0 {
		options.MaxInFlight = options.Workers
	}
	if language.Creator == nil || language.Language == "" || len(language.Extensions) == 0 {
		return nil, Report{}, fmt.Errorf("frontend: incomplete language descriptor")
	}
	if options.MaxFileBytes < 1 || options.MaxFileBytes > 1<<30 || options.Workers < 1 || options.Workers > 1024 ||
		options.MaxInFlight < 1 || options.MaxInFlight > 1024 || options.MaxStagingBytes < 1<<20 {
		return nil, Report{}, fmt.Errorf("frontend: invalid file/worker/window/staging budget")
	}
	if options.ExcludeTests && language.Language != "JAVASRC" && language.Language != "GOLANG" {
		return nil, Report{}, fmt.Errorf("frontend: --exclude-tests is not supported for %s", language.Language)
	}
	root, files, err := discover(ctx, input, options, language)
	if err != nil {
		return nil, Report{}, err
	}
	if len(files) == 0 {
		return nil, Report{}, fmt.Errorf("no %s source files found in %s", language.Language, input)
	}
	options.Workers = min(options.Workers, options.MaxInFlight, len(files))
	options.MaxInFlight = min(options.MaxInFlight, len(files))
	output := graph.NewBuilder(graph.Options{})
	metadata, err := output.AddNode(schema.MetaData)
	if err != nil {
		return nil, Report{}, err
	}
	for _, property := range []struct {
		key   schema.StringProperty
		value string
	}{{schema.Language, language.Language}, {schema.SchemaVersion, schema.Version},
		{schema.Root, filepath.ToSlash(root)}} {
		if err := output.SetString(metadata, property.key, property.value); err != nil {
			return nil, Report{}, err
		}
	}
	unknown, err := output.AddNode(schema.File)
	if err != nil {
		return nil, Report{}, err
	}
	if err := output.SetString(unknown, schema.Name, "<unknown>"); err != nil {
		return nil, Report{}, err
	}
	workContext, cancel := context.WithCancel(ctx)
	jobs := make(chan fileJob)
	results := make(chan fileResult, options.Workers)
	var workers sync.WaitGroup
	for i := 0; i < options.Workers; i++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			pool := &sync.Pool{New: func() any { return &DiffGraph{} }}
			for {
				select {
				case <-workContext.Done():
					return
				case job := <-jobs:
					diff := pool.Get().(*DiffGraph)
					diff.reset(job.file.reservation)
					result := fileResult{fileJob: job, diff: diff, pool: pool}
					source, readErr := readSource(filepath.Join(root, filepath.FromSlash(job.file.name)), job.file.size)
					result.err = readErr
					if result.err == nil {
						result.bytes = int64(len(source))
						result.err = language.Creator.Lower(workContext, job.file.name, source, diff)
					}
					select {
					case results <- result:
					case <-workContext.Done():
						result.release()
						return
					}
				}
			}
		}()
	}
	go func() { workers.Wait(); close(results) }()
	pending := make([]*fileResult, options.MaxInFlight)
	defer func() {
		cancel()
		for result := range results {
			result.release()
		}
		for _, result := range pending {
			if result != nil {
				result.release()
			}
		}
	}()
	report := Report{Language: language.Language, Workers: options.Workers, Files: make([]string, 0, len(files))}
	issued, merged, running := 0, 0, 0
	var reserved int64
	var retry *fileJob
	granted := false
	for merged < len(files) {
		var send chan fileJob
		var next fileJob
		if retry != nil {
			if running == 0 && !granted {
				reserved = settle(pending)
				free := options.MaxStagingBytes - reserved
				if free <= retry.file.reservation {
					return nil, Report{}, fmt.Errorf("%s: %w (%d bytes of staging budget left)",
						retry.file.name, ErrAllowanceExceeded, free)
				}
				retry.file.reservation = free
				reserved += free
				report.PeakReservedBytes = max(report.PeakReservedBytes, reserved)
				granted = true
			}
			if granted {
				send, next = jobs, *retry
			}
		} else if issued < len(files) && issued-merged < options.MaxInFlight {
			file := files[issued]
			if file.reservation > options.MaxStagingBytes {
				return nil, Report{}, fmt.Errorf("%s: file reservation exceeds staging budget", file.name)
			}
			if file.reservation <= options.MaxStagingBytes-reserved {
				send, next = jobs, fileJob{issued, file}
			}
		}
		select {
		case <-ctx.Done():
			return nil, Report{}, ctx.Err()
		case send <- next:
			running++
			if retry != nil {
				retry, granted = nil, false
				break
			}
			issued++
			reserved += next.file.reservation
			report.PeakReservedBytes = max(report.PeakReservedBytes, reserved)
		case result, open := <-results:
			if !open {
				if err := ctx.Err(); err != nil {
					return nil, Report{}, err
				}
				return nil, Report{}, fmt.Errorf("frontend: workers stopped before completion")
			}
			running--
			if result.err != nil {
				result.release()
			}
			pending[result.ordinal%options.MaxInFlight] = &result
			for pending[merged%options.MaxInFlight] != nil {
				completed := pending[merged%options.MaxInFlight]
				if completed.err != nil {
					if errors.Is(completed.err, ErrAllowanceExceeded) && !completed.file.retried {
						again := fileJob{completed.ordinal, completed.file}
						again.file.retried = true
						retry = &again
						pending[merged%options.MaxInFlight] = nil
						break
					}
					return nil, Report{}, fmt.Errorf("%s: %w", completed.file.name, completed.err)
				}
				if err := completed.diff.merge(ctx, output); err != nil {
					return nil, Report{}, fmt.Errorf("merge %s: %w", completed.file.name, err)
				}
				report.Files = append(report.Files, completed.file.name)
				report.Bytes += completed.bytes
				reserved -= completed.file.reservation
				completed.release()
				pending[merged%options.MaxInFlight] = nil
				merged++
				if merged == len(files) {
					break
				}
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, Report{}, err
	}
	store, _, err := output.Freeze()
	return store, report, err
}

// settle shrinks the allowance of every finished file in the window to what it staged and
// returns the sum, the budget the finished files hold until they commit. Files that failed
// hold nothing: their staging was released when their result arrived.
func settle(pending []*fileResult) int64 {
	var held int64
	for _, result := range pending {
		if result == nil || result.err != nil {
			continue
		}
		result.file.reservation = result.diff.charge
		held += result.file.reservation
	}
	return held
}

func readSource(path string, maximum int64) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maximum {
		return nil, fmt.Errorf("source is not a regular file or exceeds %d byte file limit", maximum)
	}
	data, err := io.ReadAll(io.LimitReader(file, maximum+1))
	if err == nil && int64(len(data)) > maximum {
		err = fmt.Errorf("source exceeds %d byte file limit", maximum)
	}
	return data, err
}

// isTestSource reports whether a path relative to the input root is a test source by the
// build-layout convention of the language. Java follows the Maven and Gradle layout: a file
// belongs to a source set when the directory below an src directory, at any depth, is named
// test, starts with test and a capital (testFixtures, testIntegration) or ends in Test or
// Tests (integrationTest). A directory such as src/testing is ordinary code.
func isTestSource(language, relative string) bool {
	if language != "JAVASRC" {
		return false
	}
	parts := strings.Split(relative, "/")
	for i := 0; i+2 < len(parts); i++ {
		if parts[i] != "src" {
			continue
		}
		set := parts[i+1]
		if set == "test" || strings.HasSuffix(set, "Test") || strings.HasSuffix(set, "Tests") ||
			(len(set) > 4 && strings.HasPrefix(set, "test") && set[4] >= 'A' && set[4] <= 'Z') {
			return true
		}
	}
	return false
}

func discover(ctx context.Context, input string, options Options, language Frontend) (string, []sourceFile, error) {
	absolute, err := filepath.Abs(input)
	if err != nil {
		return "", nil, err
	}
	info, err := os.Lstat(absolute)
	if err != nil {
		return "", nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", nil, fmt.Errorf("input must not be a symbolic link: %s", input)
	}
	root := absolute
	if !info.IsDir() {
		root = filepath.Dir(absolute)
	}
	var files []sourceFile
	err = filepath.WalkDir(absolute, func(filename string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		name := entry.Name()
		if entry.IsDir() {
			if filename != absolute && (strings.HasPrefix(name, ".") || name == "vendor" || name == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		if !slices.Contains(language.Extensions, filepath.Ext(name)) {
			if filename == absolute {
				return fmt.Errorf("expected %s source: %s", language.Language, input)
			}
			return nil
		}
		if filename != absolute && language.Language == "GOLANG" && !options.IncludeTests &&
			strings.HasSuffix(name, "_test.go") {
			return nil
		}
		fileInfo, err := entry.Info()
		if err != nil {
			return err
		}
		if !fileInfo.Mode().IsRegular() || fileInfo.Size() > options.MaxFileBytes {
			return fmt.Errorf("source %s is not a regular file or exceeds file limit", filename)
		}
		relative, err := filepath.Rel(root, filename)
		if err != nil {
			return err
		}
		if options.ExcludeTests && isTestSource(language.Language, filepath.ToSlash(relative)) {
			return nil
		}
		perByte := language.StagingPerByte
		if perByte <= 0 {
			perByte = DefaultStagingPerByte
		}
		reservation := min(options.MaxStagingBytes, max(1<<20, fileInfo.Size()*perByte+65536))
		files = append(files, sourceFile{name: filepath.ToSlash(relative), reservation: reservation, size: fileInfo.Size()})
		return nil
	})
	slices.SortFunc(files, func(left, right sourceFile) int { return strings.Compare(left.name, right.name) })
	return root, files, err
}
