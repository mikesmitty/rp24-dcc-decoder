//go:build cgo && !tinygo

package store

import (
	"io"
	"os"
	"testing"

	"tinygo.org/x/tinyfs"
	"tinygo.org/x/tinyfs/littlefs"
)

// newTestFS returns a formatted and mounted littlefs filesystem in memory
func newTestFS(t *testing.T) *littlefs.LFS {
	t.Helper()
	fs := littlefs.New(tinyfs.NewMemoryDevice(64, 256, 256))
	fs.Configure(&littlefs.Config{CacheSize: 128, LookaheadSize: 128, BlockCycles: 500})
	if err := fs.Format(); err != nil {
		t.Fatal(err)
	}
	if err := fs.Mount(); err != nil {
		t.Fatal(err)
	}
	return fs
}

// newTestStore returns a store with defaults like the real CV index: persistent CVs
// with non-zero defaults, a read-only persistent CV and a volatile CV
func newTestStore() *Store {
	s := &Store{data: make(map[uint16]Data)}
	s.SetDefault(1, 3, Persistent)           // Short address
	s.SetDefault(5, 255, Persistent)         // Vmax
	s.SetDefault(7, 2, Persistent|ReadOnly)  // Firmware version
	s.SetDefault(29, 0b00000010, Persistent) // 28/128 speed steps
	s.SetDefault(30, 0, Volatile)            // Error code
	s.SetDefault(119, 20, Persistent)        // Last CV in use
	s.SetDefault(256, 9, Persistent)         // Last CV in the file
	return s
}

// loadFile opens an index file the way LoadIndex does and loads it into s
func loadFile(t *testing.T, fs *littlefs.LFS, s *Store, name string) {
	t.Helper()
	_, err := fs.Stat(name)
	exists := err == nil
	f, err := fs.OpenFile(name, os.O_RDWR|os.O_CREATE)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := s.loadIndexFile(f.(*littlefs.File), exists); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, fs *littlefs.LFS, name string) []byte {
	t.Helper()
	f, err := fs.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	b, err := io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func writeFile(t *testing.T, fs *littlefs.LFS, name string, b []byte) {
	t.Helper()
	f, err := fs.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(b); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func expectCVs(t *testing.T, s *Store, want map[uint16]uint8) {
	t.Helper()
	for cvNumber, v := range want {
		if got, _ := s.CV(cvNumber); got != v {
			t.Errorf("CV%d = %d, want %d", cvNumber, got, v)
		}
	}
}

func TestLoadIndexFileNewFileGetsDefaults(t *testing.T) {
	fs := newTestFS(t)
	s := newTestStore()
	loadFile(t, fs, s, "index0.bin")

	b := readFile(t, fs, "index0.bin")
	if len(b) != indexFileSize {
		t.Fatalf("new index file is %d bytes, want %d", len(b), indexFileSize)
	}
	wantFile := map[int]uint8{1: 3, 5: 255, 7: 2, 29: 0b00000010, 30: 0, 119: 20, 256: 9}
	for cvNumber, v := range wantFile {
		if b[cvNumber-1] != v {
			t.Errorf("new file byte for CV%d = %d, want %d", cvNumber, b[cvNumber-1], v)
		}
	}

	// A fresh store loading the new file must come up with the defaults, not 0
	s2 := newTestStore()
	loadFile(t, fs, s2, "index0.bin")
	expectCVs(t, s2, map[uint16]uint8{1: 3, 5: 255, 29: 0b00000010, 119: 20, 256: 9})
}

func TestLoadIndexFileReloadsSavedCVs(t *testing.T) {
	fs := newTestFS(t)
	img := make([]byte, indexFileSize)
	img[1-1] = 42          // CV1 short address
	img[5-1] = 200         // CV5 Vmax
	img[7-1] = 1           // CV7 read-only version from older firmware
	img[29-1] = 0b00100110 // CV29 long address, 28/128 steps, analog
	img[30-1] = 7          // CV30 is volatile and must not be loaded
	writeFile(t, fs, "index0.bin", img)

	s := newTestStore()
	loadFile(t, fs, s, "index0.bin")

	// Saved values load, read-only and volatile CVs keep their defaults
	expectCVs(t, s, map[uint16]uint8{1: 42, 5: 200, 7: 2, 29: 0b00100110, 30: 0, 119: 0, 256: 0})

	// A complete file isn't rewritten
	if b := readFile(t, fs, "index0.bin"); b[7-1] != 1 || b[30-1] != 7 {
		t.Errorf("complete index file was modified: CV7 byte %d, CV30 byte %d", b[7-1], b[30-1])
	}
}

func TestLoadIndexFileCompletesShortFile(t *testing.T) {
	fs := newTestFS(t)
	img := make([]byte, 10)
	img[1-1] = 42  // CV1
	img[5-1] = 100 // CV5
	writeFile(t, fs, "index0.bin", img)

	s := newTestStore()
	loadFile(t, fs, s, "index0.bin")

	// CVs inside the short file load, the rest come up as defaults
	expectCVs(t, s, map[uint16]uint8{1: 42, 5: 100, 29: 0b00000010, 119: 20, 256: 9})

	// and the missing part of the file is written with those defaults
	b := readFile(t, fs, "index0.bin")
	if len(b) != indexFileSize {
		t.Fatalf("completed index file is %d bytes, want %d", len(b), indexFileSize)
	}
	if b[1-1] != 42 || b[5-1] != 100 || b[29-1] != 0b00000010 || b[256-1] != 9 {
		t.Errorf("completed index file has CV1=%d CV5=%d CV29=%d CV256=%d, want 42 100 2 9",
			b[1-1], b[5-1], b[29-1], b[256-1])
	}
}
