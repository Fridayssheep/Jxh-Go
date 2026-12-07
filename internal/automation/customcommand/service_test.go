package customcommand

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/zjutjh/jxh-go/internal/management/auth"
)

type stubCommandStore struct {
	commands []Command
}

func (s *stubCommandStore) CommandNameExists(context.Context, string, string) (bool, error) {
	return false, nil
}
func (s *stubCommandStore) CreateCommand(context.Context, CreateMutation) (Command, error) {
	return Command{}, errors.New("not implemented")
}
func (s *stubCommandStore) GetCommand(context.Context, string) (Command, bool, error) {
	return Command{}, false, nil
}
func (s *stubCommandStore) ListCommands(context.Context, ListQuery) (Page[Command], error) {
	return Page[Command]{Items: append([]Command(nil), s.commands...)}, nil
}
func (s *stubCommandStore) UpdateCommand(context.Context, UpdateMutation) (Command, error) {
	return Command{}, errors.New("not implemented")
}
func (s *stubCommandStore) DeleteCommand(context.Context, DeleteMutation) error { return nil }
func (s *stubCommandStore) ListCommandRuns(context.Context, RunListQuery) (Page[Run], error) {
	return Page[Run]{}, nil
}
func (s *stubCommandStore) RecordCommandRun(context.Context, Run) (Run, error) {
	return Run{}, errors.New("not implemented")
}

func TestLoadRegistrySkipsDynamicReservedConflict(t *testing.T) {
	reserved := []string{"/demo"}
	store := &stubCommandStore{commands: []Command{{
		ID: "cmd_1", Definition: Definition{Name: "/demo"}, Status: StatusActive, Enabled: true,
	}}}
	service, err := NewService(Options{
		Store: store, Now: time.Now,
		ReservedNames: func() []string { return append([]string(nil), reserved...) },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	if err := service.LoadRegistry(context.Background()); err != nil {
		t.Fatalf("conflicting stored command must not break startup: %v", err)
	}
	if _, matched := service.registry.Match("/demo", "123"); matched {
		t.Fatal("reserved conflicting command must be skipped")
	}

	reserved = append(reserved, "/new")
	_, err = service.Create(context.Background(), auth.Principal{Role: auth.RoleSuperAdmin}, Definition{Name: "/new"}, auth.MutationContext{RequestID: "req"})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("new reserved command create error = %v, want ErrConflict", err)
	}
}
