package plugin

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

var (
	pluginIDPattern    = regexp.MustCompile(`^[a-z][a-z0-9-]{1,63}$`)
	pageKeyPattern     = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	commandNamePattern = regexp.MustCompile(`^/[a-zA-Z0-9_-]{1,32}$`)
)

var reservedCommands = map[string]struct{}{
	"/test": {}, "/reload": {}, "/q": {}, "/ai": {}, "/admin": {},
}

func ParseManifest(data []byte) (Manifest, error) {
	var manifest Manifest
	if err := yaml.Unmarshal(data, &manifest); err != nil {
		return Manifest{}, fmt.Errorf("decode plugin manifest: %w", err)
	}
	if err := normalizeManifest(&manifest); err != nil {
		return Manifest{}, err
	}
	return manifest, nil
}

func normalizeManifest(manifest *Manifest) error {
	manifest.ID = strings.TrimSpace(manifest.ID)
	manifest.Name = strings.TrimSpace(manifest.Name)
	manifest.Description = strings.TrimSpace(manifest.Description)
	manifest.Version = strings.TrimSpace(manifest.Version)
	manifest.Icon = strings.TrimSpace(manifest.Icon)
	if !pluginIDPattern.MatchString(manifest.ID) {
		return fmt.Errorf("plugin id is invalid")
	}
	if manifest.Name == "" || utf8.RuneCountInString(manifest.Name) > 64 {
		return fmt.Errorf("plugin name is invalid")
	}
	if utf8.RuneCountInString(manifest.Description) > 500 {
		return fmt.Errorf("plugin description is too long")
	}
	if manifest.Version == "" || utf8.RuneCountInString(manifest.Version) > 32 {
		return fmt.Errorf("plugin version is invalid")
	}
	if manifest.Icon != "" && !pageKeyPattern.MatchString(manifest.Icon) {
		return fmt.Errorf("plugin icon is invalid")
	}
	if manifest.Order == 0 {
		manifest.Order = 100
	}
	if manifest.Order < 0 || manifest.Order > 10000 {
		return fmt.Errorf("plugin order is invalid")
	}
	if len(manifest.Pages) == 0 {
		manifest.Pages = []Page{{Key: "overview", Label: "概览", Kind: PageOverview}}
	}
	seenPages := make(map[string]struct{}, len(manifest.Pages))
	for index := range manifest.Pages {
		page := &manifest.Pages[index]
		page.Key = strings.TrimSpace(page.Key)
		page.Label = strings.TrimSpace(page.Label)
		page.Icon = strings.TrimSpace(page.Icon)
		page.URL = strings.TrimSpace(page.URL)
		if !pageKeyPattern.MatchString(page.Key) {
			return fmt.Errorf("plugin page key is invalid")
		}
		if _, duplicate := seenPages[page.Key]; duplicate {
			return fmt.Errorf("plugin page key is duplicated")
		}
		seenPages[page.Key] = struct{}{}
		if page.Label == "" || utf8.RuneCountInString(page.Label) > 64 {
			return fmt.Errorf("plugin page label is invalid")
		}
		if page.Icon != "" && !pageKeyPattern.MatchString(page.Icon) {
			return fmt.Errorf("plugin page icon is invalid")
		}
		switch page.Kind {
		case PageOverview, PageGroups, PageCommands:
			if page.URL != "" {
				return fmt.Errorf("plugin page %q must not have a url", page.Key)
			}
		case PageLink:
			if err := validateHTTPURL(page.URL); err != nil {
				return fmt.Errorf("plugin page %q url: %w", page.Key, err)
			}
		default:
			return fmt.Errorf("plugin page kind is invalid")
		}
	}

	seenCommands := make(map[string]struct{}, len(manifest.Commands))
	for index := range manifest.Commands {
		command := &manifest.Commands[index]
		command.Name = strings.TrimSpace(command.Name)
		command.Description = strings.TrimSpace(command.Description)
		command.URL = strings.TrimSpace(command.URL)
		if !commandNamePattern.MatchString(command.Name) {
			return fmt.Errorf("plugin command name is invalid")
		}
		if _, reserved := reservedCommands[command.Name]; reserved {
			return fmt.Errorf("plugin command %q is reserved", command.Name)
		}
		if _, duplicate := seenCommands[command.Name]; duplicate {
			return fmt.Errorf("plugin command %q is duplicated", command.Name)
		}
		seenCommands[command.Name] = struct{}{}
		for aliasIndex, alias := range command.Aliases {
			alias = strings.TrimSpace(alias)
			if !commandNamePattern.MatchString(alias) {
				return fmt.Errorf("plugin command alias is invalid")
			}
			if _, reserved := reservedCommands[alias]; reserved {
				return fmt.Errorf("plugin command alias %q is reserved", alias)
			}
			if _, duplicate := seenCommands[alias]; duplicate {
				return fmt.Errorf("plugin command alias %q is duplicated", alias)
			}
			seenCommands[alias] = struct{}{}
			command.Aliases[aliasIndex] = alias
		}
		if utf8.RuneCountInString(command.Description) > 200 {
			return fmt.Errorf("plugin command description is too long")
		}
		switch command.Permission {
		case "", PermissionEveryone:
			command.Permission = PermissionEveryone
		case PermissionGroupAdmin, PermissionMaintainer:
		default:
			return fmt.Errorf("plugin command permission is invalid")
		}
		if command.TimeoutMS == 0 {
			command.TimeoutMS = 1500
		}
		if command.TimeoutMS < 100 || command.TimeoutMS > 5000 {
			return fmt.Errorf("plugin command timeout is invalid")
		}
		if err := validateHTTPURL(command.URL); err != nil {
			return fmt.Errorf("plugin command url: %w", err)
		}
	}

	seenObserve := make(map[string]struct{}, len(manifest.Events.Observe))
	for index, event := range manifest.Events.Observe {
		event = strings.TrimSpace(event)
		if event != "group_message" {
			return fmt.Errorf("plugin observed event %q is unsupported", event)
		}
		if _, duplicate := seenObserve[event]; duplicate {
			return fmt.Errorf("plugin observed event is duplicated")
		}
		seenObserve[event] = struct{}{}
		manifest.Events.Observe[index] = event
	}
	manifest.Events.ObserveURL = strings.TrimSpace(manifest.Events.ObserveURL)
	if len(manifest.Events.Observe) > 0 {
		if err := validateHTTPURL(manifest.Events.ObserveURL); err != nil {
			return fmt.Errorf("plugin observe url: %w", err)
		}
	} else if manifest.Events.ObserveURL != "" {
		return fmt.Errorf("plugin observe url requires at least one observed event")
	}
	return nil
}

func validateHTTPURL(value string) error {
	if value == "" {
		return fmt.Errorf("url is required")
	}
	parsed, err := url.Parse(value)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return fmt.Errorf("url must be an absolute http(s) address")
	}
	if parsed.User != nil {
		return fmt.Errorf("url must not contain credentials")
	}
	return nil
}

func commandNameSet(manifest Manifest) map[string]struct{} {
	set := make(map[string]struct{}, len(manifest.Commands)*2)
	for _, command := range manifest.Commands {
		set[command.Name] = struct{}{}
		for _, alias := range command.Aliases {
			set[alias] = struct{}{}
		}
	}
	return set
}
