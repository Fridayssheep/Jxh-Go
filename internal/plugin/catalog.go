package plugin

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const catalogCacheTTL = 2 * time.Second

type Catalog struct {
	dir string

	mu        sync.Mutex
	loadedAt  time.Time
	manifests map[string]Manifest
	invalid   []Invalid
}

func NewCatalog(dir string) *Catalog {
	return &Catalog{dir: strings.TrimSpace(dir)}
}

func (c *Catalog) Dir() string {
	if c == nil {
		return ""
	}
	return c.dir
}

func (c *Catalog) All() ([]Manifest, []Invalid) {
	c.ensureFresh()
	c.mu.Lock()
	defer c.mu.Unlock()
	items := make([]Manifest, 0, len(c.manifests))
	for _, manifest := range c.manifests {
		items = append(items, manifest)
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].Order != items[j].Order {
			return items[i].Order < items[j].Order
		}
		return items[i].ID < items[j].ID
	})
	return items, append([]Invalid(nil), c.invalid...)
}

func (c *Catalog) Get(id string) (Manifest, bool) {
	c.ensureFresh()
	c.mu.Lock()
	defer c.mu.Unlock()
	manifest, ok := c.manifests[id]
	return manifest, ok
}

func (c *Catalog) Command(name string) (Manifest, Command, bool) {
	c.ensureFresh()
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, manifest := range c.manifests {
		for _, command := range manifest.Commands {
			if command.Name == name {
				return manifest, command, true
			}
			for _, alias := range command.Aliases {
				if alias == name {
					return manifest, command, true
				}
			}
		}
	}
	return Manifest{}, Command{}, false
}

func (c *Catalog) ReservedCommands() []string {
	c.ensureFresh()
	c.mu.Lock()
	defer c.mu.Unlock()
	set := make(map[string]struct{}, len(reservedCommands))
	for name := range reservedCommands {
		set[name] = struct{}{}
	}
	for _, manifest := range c.manifests {
		for name := range commandNameSet(manifest) {
			set[name] = struct{}{}
		}
	}
	out := make([]string, 0, len(set))
	for name := range set {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func (c *Catalog) ensureFresh() {
	c.mu.Lock()
	if c.dir == "" {
		c.manifests = map[string]Manifest{}
		c.invalid = nil
		c.loadedAt = time.Now()
		c.mu.Unlock()
		return
	}
	if !c.loadedAt.IsZero() && time.Since(c.loadedAt) < catalogCacheTTL {
		c.mu.Unlock()
		return
	}
	c.mu.Unlock()

	started := time.Now()
	manifests, invalid := c.scan()

	c.mu.Lock()
	defer c.mu.Unlock()
	if started.After(c.loadedAt) {
		c.manifests = manifests
		c.invalid = invalid
		c.loadedAt = started
	}
}

func (c *Catalog) scan() (map[string]Manifest, []Invalid) {
	manifests := make(map[string]Manifest)
	invalid := make([]Invalid, 0)

	root, err := filepath.Abs(c.dir)
	if err != nil {
		return manifests, []Invalid{{Directory: c.dir, Error: "resolve plugin directory failed"}}
	}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return manifests, invalid
		}
		return manifests, []Invalid{{Directory: c.dir, Error: "resolve plugin directory failed"}}
	}
	entries, err := os.ReadDir(realRoot)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return manifests, invalid
		}
		return manifests, []Invalid{{Directory: c.dir, Error: "read plugin directory failed"}}
	}

	seenCommands := make(map[string]string)
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		directory := entry.Name()
		if _, statErr := os.Lstat(filepath.Join(realRoot, directory, "plugin.yaml")); statErr != nil {
			if errors.Is(statErr, os.ErrNotExist) {
				continue
			}
			invalid = append(invalid, Invalid{Directory: directory, Error: "inspect plugin.yaml failed"})
			continue
		}
		manifest, parseErr := c.loadManifest(realRoot, directory)
		if parseErr != nil {
			invalid = append(invalid, Invalid{Directory: directory, Error: parseErr.Error()})
			continue
		}
		if existing, duplicate := manifests[manifest.ID]; duplicate {
			invalid = append(invalid, Invalid{
				Directory: directory,
				Error:     fmt.Sprintf("plugin id %q is already provided by %s", manifest.ID, existing.Directory),
			})
			continue
		}
		conflict := ""
		for name := range commandNameSet(manifest) {
			if other, exists := seenCommands[name]; exists {
				conflict = fmt.Sprintf("command %q is already registered by %s", name, other)
				break
			}
		}
		if conflict != "" {
			invalid = append(invalid, Invalid{Directory: directory, Error: conflict})
			continue
		}
		for name := range commandNameSet(manifest) {
			seenCommands[name] = manifest.ID
		}
		manifests[manifest.ID] = manifest
	}
	sort.Slice(invalid, func(i, j int) bool { return invalid[i].Directory < invalid[j].Directory })
	return manifests, invalid
}

func (c *Catalog) loadManifest(root, directory string) (Manifest, error) {
	path := filepath.Join(root, directory)
	realPath, err := filepath.EvalSymlinks(path)
	if err != nil || (realPath != root && !strings.HasPrefix(realPath, root+string(os.PathSeparator))) {
		return Manifest{}, fmt.Errorf("plugin directory escapes the plugin root")
	}
	manifestPath := filepath.Join(realPath, "plugin.yaml")
	info, err := os.Lstat(manifestPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Manifest{}, fmt.Errorf("plugin.yaml is missing")
		}
		return Manifest{}, fmt.Errorf("read plugin.yaml failed")
	}
	if !info.Mode().IsRegular() {
		return Manifest{}, fmt.Errorf("plugin.yaml must be a regular file")
	}
	file, err := os.Open(manifestPath)
	if err != nil {
		return Manifest{}, fmt.Errorf("read plugin.yaml failed")
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 64*1024+1))
	if err != nil {
		return Manifest{}, fmt.Errorf("read plugin.yaml failed")
	}
	if len(data) > 64*1024 {
		return Manifest{}, fmt.Errorf("plugin.yaml is too large")
	}
	manifest, err := ParseManifest(data)
	if err != nil {
		return Manifest{}, err
	}
	if manifest.ID != directory {
		return Manifest{}, fmt.Errorf("plugin id must match its directory name")
	}
	manifest.Directory = directory
	return manifest, nil
}
