package remote_test

import (
	"context"
	"strings"
	"testing"

	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/remote/remotetest"
)

func TestWalk(t *testing.T) {
	m := remotetest.NewMem(map[string]string{"www/a.php": "a", "www/x/b.php": "b", "www/x/y/c.php": "c", "other/d": "d"})
	var got []string
	err := remote.Walk(context.Background(), m, "www", func(e remote.Entry) error {
		got = append(got, e.Path)
		if e.Path == "www/x/y" {
			return remote.ErrSkipDir
		}
		return nil
	})
	if err != nil || strings.Join(got, ",") != "www/a.php,www/x,www/x/b.php,www/x/y" {
		t.Errorf("walk = %v, %v", got, err)
	}
}
