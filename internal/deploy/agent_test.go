package deploy

import (
	"context"
	"strings"
	"testing"

	"github.com/rasalas/hoist/internal/agent"
	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote/remotetest"
)

func TestUploadAgentAndRemoveIt(t *testing.T) {
	for _, inFile := range []bool{false, true} {
		mem := remotetest.NewMem(map[string]string{"/www/public/index.php": "x", "/www/.hoist/lock.json": "{}"})
		s, err := agent.New(nil, "0a1b2c3d4e5f6071", 1, 1, inFile)
		if err != nil {
			t.Fatal(err)
		}
		remove, err := UploadAgent(context.Background(), mem, "/www/public", "/www", s)
		if err != nil {
			t.Fatal(err)
		}
		script := "/www/public/" + s.Name()
		if got, _ := mem.Get(script); got != string(s.Source()) || !meta.IsReserved(script) {
			t.Errorf("script %q", got)
		}
		key, ok := mem.Get(meta.AgentFile("/www", s.ID, meta.AgentKey))
		if ok != inFile || (inFile && strings.TrimSpace(key) != strings.TrimSpace(string(s.KeyFile()))) {
			t.Errorf("key in file %v: %q %v", inFile, key, ok)
		}
		// What the agent writes itself goes too.
		mem.Put(meta.AgentFile("/www", s.ID, meta.AgentSeq), "3")
		mem.Put(meta.AgentFile("/www", s.ID, meta.AgentStatus), "{}")
		if err := remove(context.Background()); err != nil {
			t.Fatal(err)
		}
		for _, p := range mem.Paths() {
			if strings.Contains(p, "hoist-agent-") {
				t.Errorf("left %s", p)
			}
		}
	}
}

func TestUploadAgentCleansUpAfterAFailedUpload(t *testing.T) {
	mem := remotetest.NewMem(map[string]string{"/www/index.php": "x"})
	f := &remotetest.Faults{Client: mem, OnUpload: func(p string) error {
		if strings.HasSuffix(p, ".php") {
			return remotetest.ErrInjected
		}
		return nil
	}}
	s, _ := agent.New(nil, "0a1b2c3d4e5f6071", 1, 1, true)
	remove, err := UploadAgent(context.Background(), f, "/www/public", "/www", s)
	if err == nil {
		t.Fatal("upload should fail")
	}
	if err := remove(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, p := range mem.Paths() {
		if strings.Contains(p, "hoist-agent-") {
			t.Errorf("left %s", p)
		}
	}
}
