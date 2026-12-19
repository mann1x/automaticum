package main

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/mann1x/automaticum/internal/docker"
)

// The images a build replaced go newest first, so a layer goes before the
// base it was built on; one a container uses is kept and said so, and
// nothing stops the others.
func TestDropReplaced(t *testing.T) {
	var order []string
	rm := func(_ context.Context, id string) error {
		order = append(order, id)
		if id == "sha256:bbbbbbbbbbbbbbbb" {
			return &docker.Error{Status: http.StatusConflict, Message: "image is being used by stopped container 1234"}
		}
		return nil
	}
	var out strings.Builder
	dropReplaced(context.Background(), rm, []string{"sha256:aaaaaaaaaaaaaaaa", "sha256:bbbbbbbbbbbbbbbb", "sha256:cccccccccccccccc"}, &out)
	if strings.Join(order, " ") != "sha256:cccccccccccccccc sha256:bbbbbbbbbbbbbbbb sha256:aaaaaaaaaaaaaaaa" {
		t.Fatalf("order %v", order)
	}
	got := out.String()
	for _, want := range []string{"removed the replaced image cccccccccccc", "kept the replaced image bbbbbbbbbbbb: docker: 409", "removed the replaced image aaaaaaaaaaaa"} {
		if !strings.Contains(got, want) {
			t.Errorf("output %q lacks %q", got, want)
		}
	}
}
