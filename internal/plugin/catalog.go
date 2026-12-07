package plugin

import (
	"errors"
	"fmt"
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
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reloadLocked()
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
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reloadLocked()
	manifest, ok := c.manifests[id]
	return manifest, ok
}

func (c *Catalog) Command(name string) (Manifest, Command, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reloadLocked()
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
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reloadLocked()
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

func (c *Catalog) reloadLocked() {
	if c.dir == "" {
		c.manifests = map[string]Manifest{}
		c.invalid = nil
		c.loadedAt = time.Now()
		return
	}
	if !c.loadedAt.IsZero() && time.Since(c.loadedAt) < catalogCacheTTL {
		return
	}
	c.loadedAt = time.Now()
	c.manifests = make(map[string]Manifest)
	c.invalid = nil

	root, err := filepath.Abs(c.dir)
	if err != nil {
		c.invalid = []Invalid{{Directory: c.dir, Error: "resolve plugin directory failed"}}
		return
	}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return
		}
		c.invalid = []Invalid{{Directory: c.dir, Error: "resolve plugin directory failed"}}
		return
	}
	entries, err := os.ReadDir(realRoot)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return
		}
		c.invalid = []Invalid{{Directory: c.dir, Error: "read plugin directory failed"}}
		return
	}

	seenCommands := make(map[string]string)
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		directory := entry.Name()
		if _, statErr := os.Stat(filepath.Join(realRoot, directory, "plugin.yaml")); statErr != nil {
			if errors.Is(statErr, os.ErrNotExist) {
				continue
			}
			c.invalid = append(c.invalid, Invalid{Directory: directory, Error: "inspect plugin.yaml failed"})
			continue
		}
		manifest, parseErr := c.loadManifest(realRoot, directory)
		if parseErr != nil {
			c.invalid = append(c.invalid, Invalid{Directory: directory, Error: parseErr.Error()})
			continue
		}
		if existing, duplicate := c.manifests[manifest.ID]; duplicate {
			c.invalid = append(c.invalid, Invalid{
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
			c.invalid = append(c.invalid, Invalid{Directory: directory, Error: conflict})
			continue
		}
		for name := range commandNameSet(manifest) {
			seenCommands[name] = manifest.ID
		}
		c.manifests[manifest.ID] = manifest
	}
	sort.Slice(c.invalid, func(i, j int) bool { return c.invalid[i].Directory < c.invalid[j].Directory })
}

func (c *Catalog) loadManifest(root, directory string) (Manifest, error) {
	path := filepath.Join(root, directory)
	realPath, err := filepath.EvalSymlinks(path)
	if err != nil || (realPath != root && !strings.HasPrefix(realPath, root+string(os.PathSeparator))) {
		return Manifest{}, fmt.Errorf("plugin directory escapes the plugin root")
	}
	data, err := os.ReadFile(filepath.Join(realPath, "plugin.yaml"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Manifest{}, fmt.Errorf("plugin.yaml is missing")
		}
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
