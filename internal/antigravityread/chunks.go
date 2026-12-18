package antigravityread

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
)

var chunkName = regexp.MustCompile(`^[0-9]{8}\.jsonl$`)

// ChunkDir returns the directory of a numbered transcript chunk, or the
// directory itself if supplied. Other paths return an empty string.
func ChunkDir(path string) string {
	path = filepath.Clean(path)
	if chunkName.MatchString(filepath.Base(path)) {
		path = filepath.Dir(path)
	}
	switch filepath.Base(path) {
	case "transcript", "transcript_full":
		chunks := filepath.Dir(path)
		logs := filepath.Dir(chunks)
		if filepath.Base(chunks) == "chunks" && filepath.Base(logs) == "logs" && filepath.Base(filepath.Dir(logs)) == ".system_generated" {
			return path
		}
	}
	return ""
}

func compactTranscript(path string) bool {
	if dir := ChunkDir(path); dir != "" {
		return filepath.Base(dir) == "transcript"
	}
	return filepath.Base(path) == "transcript.jsonl"
}

// OpenTranscript opens one native byte stream. A path into a chunk directory
// selects the entire sequence. Boundaries can fall inside a UTF-8 encoding.
func OpenTranscript(path string) (io.ReadCloser, error) {
	dir := ChunkDir(path)
	if dir == "" {
		return os.Open(path)
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, file := range files {
		if !chunkName.MatchString(file.Name()) {
			continue
		}
		if want := fmt.Sprintf("%08d.jsonl", len(names)); file.Name() != want {
			return nil, fmt.Errorf("%s: missing chunk %s", dir, want)
		}
		if !file.Type().IsRegular() {
			return nil, fmt.Errorf("%s: invalid chunk %s", dir, file.Name())
		}
		names = append(names, file.Name())
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("%s: no transcript chunks", dir)
	}
	return &chunkReader{dir: dir, names: names}, nil
}

type chunkReader struct {
	dir   string
	names []string
	file  *os.File
}

func (r *chunkReader) Read(p []byte) (int, error) {
	for {
		if r.file == nil {
			if len(r.names) == 0 {
				return 0, io.EOF
			}
			f, err := os.OpenInRoot(r.dir, r.names[0])
			if err != nil {
				return 0, err
			}
			r.file, r.names = f, r.names[1:]
		}
		n, err := r.file.Read(p)
		if err != io.EOF {
			return n, err
		}
		err = r.file.Close()
		r.file = nil
		if n != 0 || err != nil {
			return n, err
		}
	}
}

func (r *chunkReader) Close() error {
	r.names = nil
	if r.file != nil {
		err := r.file.Close()
		r.file = nil
		return err
	}
	return nil
}
