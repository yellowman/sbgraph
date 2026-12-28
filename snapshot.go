package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// One atomic snapshot per private cache directory. A warm hit is immutable:
// source contents, path, parse options and parser version all have to match.
const snapshotLimit = 24 << 20

type snapshot struct {
	dir                string
	prefix             string
	entries            map[string][]byte
	live               map[string]bool
	used, hits, misses int
	dirty              bool
}

func loadSnapshot(dir, root string, r request) (*snapshot, error) {
	if dir == "" {
		return nil, nil
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	st, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !st.IsDir() || st.Mode().Perm()&0077 != 0 {
		return nil, errors.New("use a private cache directory (mode 0700)")
	}
	base, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	flags, _ := json.Marshal([]any{r.Defines, r.Values})
	c := &snapshot{dir: dir, prefix: version + "\x00" + hdlFactsVersion + "\x00" + base + "\x00" + string(flags) + "\x00", entries: map[string][]byte{}, live: map[string]bool{}}
	f, err := os.Open(filepath.Join(dir, "sbgraph.cache"))
	if os.IsNotExist(err) {
		return c, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if err = json.NewDecoder(io.LimitReader(f, 36<<20)).Decode(&c.entries); err != nil || c.entries == nil {
		c.entries = map[string][]byte{}
		c.dirty = true
	}
	return c, nil
}
func (c *snapshot) key(f file) string {
	return c.keyBytes(f.Path, []byte(f.Text))
}
func (c *snapshot) keyBytes(path string, data []byte) string {
	h := sha256.New()
	io.WriteString(h, c.prefix)
	io.WriteString(h, path)
	h.Write([]byte{0})
	h.Write(data)
	return fmt.Sprintf("%x", h.Sum(nil))
}
func (c *snapshot) save() error {
	if !c.dirty && len(c.live) == len(c.entries) {
		return nil
	}
	for k := range c.entries {
		if !c.live[k] {
			delete(c.entries, k)
		}
	}
	f, err := os.CreateTemp(c.dir, ".sbgraph-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(c.entries)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), filepath.Join(c.dir, "sbgraph.cache"))
}
