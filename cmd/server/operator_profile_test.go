package main

import (
	"context"
	"errors"
	"testing"

	"health-receiver/internal/registry"
)

type fakeOperatorLookup struct {
	user *registry.User
	err  error
}

func (f fakeOperatorLookup) GetBySchema(context.Context, string) (*registry.User, error) {
	return f.user, f.err
}

func TestIsOperatorProfile(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name   string
		legacy bool
		reg    operatorLookup
		want   bool
	}{
		{name: "legacy single user is the operator", legacy: true, want: true},
		{name: "admin profile", reg: fakeOperatorLookup{user: &registry.User{IsAdmin: true}}, want: true},
		{name: "regular profile", reg: fakeOperatorLookup{user: &registry.User{IsAdmin: false}}, want: false},
		{name: "lookup error fails closed", reg: fakeOperatorLookup{err: errors.New("down")}, want: false},
		{name: "missing user fails closed", reg: fakeOperatorLookup{}, want: false},
		{name: "no registry fails closed", reg: nil, want: false},
		{name: "typed nil registry fails closed", reg: (*registry.Registry)(nil), want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isOperatorProfile(ctx, tt.legacy, tt.reg, "health_x"); got != tt.want {
				t.Fatalf("isOperatorProfile = %v, want %v", got, tt.want)
			}
		})
	}
}
