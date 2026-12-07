package plugin

import "time"

// Status is the runtime state reported by the gateway heartbeat. It is kept in
// memory only; it deliberately survives no restart because plugins re-announce
// themselves by heartbeating.
type Status string

const (
	StatusUnknown Status = "unknown"
	StatusOnline  Status = "online"
	StatusOffline Status = "offline"
)

type PageKind string

const (
	PageOverview PageKind = "overview"
	PageGroups   PageKind = "groups"
	PageCommands PageKind = "commands"
	PageLink     PageKind = "link"
)

type Page struct {
	Key   string   `yaml:"key" json:"key"`
	Label string   `yaml:"label" json:"label"`
	Icon  string   `yaml:"icon" json:"icon"`
	Kind  PageKind `yaml:"kind" json:"kind"`
	URL   string   `yaml:"url,omitempty" json:"url,omitempty"`
}

type CommandPermission string

const (
	PermissionEveryone   CommandPermission = "everyone"
	PermissionGroupAdmin CommandPermission = "group_admin"
	PermissionMaintainer CommandPermission = "maintainer"
)

type Command struct {
	Name           string            `yaml:"name" json:"name"`
	Aliases        []string          `yaml:"aliases,omitempty" json:"aliases,omitempty"`
	Description    string            `yaml:"description,omitempty" json:"description,omitempty"`
	Permission     CommandPermission `yaml:"permission" json:"permission"`
	RequireMention bool              `yaml:"require_mention,omitempty" json:"require_mention"`
	URL            string            `yaml:"url" json:"url"`
	TimeoutMS      int               `yaml:"timeout_ms,omitempty" json:"timeout_ms,omitempty"`
}

type Events struct {
	Observe    []string `yaml:"observe,omitempty" json:"observe,omitempty"`
	ObserveURL string   `yaml:"observe_url,omitempty" json:"observe_url,omitempty"`
}

type Manifest struct {
	ID             string    `yaml:"id" json:"id"`
	Name           string    `yaml:"name" json:"name"`
	Description    string    `yaml:"description,omitempty" json:"description,omitempty"`
	Version        string    `yaml:"version" json:"version"`
	Icon           string    `yaml:"icon,omitempty" json:"icon,omitempty"`
	Order          int       `yaml:"order,omitempty" json:"order"`
	DefaultEnabled bool      `yaml:"default_enabled,omitempty" json:"default_enabled"`
	Pages          []Page    `yaml:"pages,omitempty" json:"pages"`
	Commands       []Command `yaml:"commands,omitempty" json:"commands"`
	Events         Events    `yaml:"events,omitempty" json:"events"`
	Directory      string    `yaml:"-" json:"-"`
}

type Invalid struct {
	Directory string `json:"directory"`
	Error     string `json:"error"`
}

type RuntimeStatus struct {
	Status     Status     `json:"status"`
	LastSeenAt *time.Time `json:"last_seen_at,omitempty"`
	LastSendAt *time.Time `json:"last_send_at,omitempty"`
}

type Setting struct {
	PluginID         string
	ScopeType        string
	GroupID          *int64
	Enabled          bool
	SettingsJSON     []byte
	Revision         uint64
	UpdatedAt        time.Time
	UpdatedByType    string
	UpdatedByUserID  *string
	UpdatedByDisplay string
}

const (
	ScopeGlobal = "global"
	ScopeGroup  = "group"
)
