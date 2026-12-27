package playbook

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"digital-twin-platform/api/internal/model"
)

func basePlaybook(nodes []model.PlaybookNode, edges []model.PlaybookEdge) model.Playbook {
	return model.Playbook{
		Name: "测试预案", Enabled: true,
		Trigger: model.PlaybookTrigger{EventTypes: []string{"person"}, Severities: []string{"warn"}},
		Nodes:   nodes, Edges: edges,
	}
}

func n(id, typ string) model.PlaybookNode {
	return model.PlaybookNode{ID: id, Type: typ}
}

func TestValidateOK(t *testing.T) {
	pb := basePlaybook([]model.PlaybookNode{n("a", TypeNotify), n("b", TypeOrder), n("c", TypeReplay)},
		[]model.PlaybookEdge{{From: "a", To: "b"}, {From: "a", To: "c"}})
	if err := Validate(&pb); err != nil {
		t.Fatalf("valid playbook rejected: %v", err)
	}
	if pb.Nodes[0].Name == "" {
		t.Fatal("empty node name should default to type")
	}
}

func TestValidateErrors(t *testing.T) {
	cases := []struct {
		name string
		pb   model.Playbook
		want string
	}{
		{"empty name", model.Playbook{Nodes: []model.PlaybookNode{n("a", TypeNotify)}}, "name is required"},
		{"no nodes", basePlaybook(nil, nil), "at least one action node"},
		{"duplicate id", basePlaybook([]model.PlaybookNode{n("a", TypeNotify), n("a", TypeOrder)}, nil), "duplicate node id"},
		{"empty id", basePlaybook([]model.PlaybookNode{n("", TypeNotify)}, nil), "id is required"},
		{"unknown type", basePlaybook([]model.PlaybookNode{n("a", "launch_missile")}, nil), "unsupported type"},
		{"bad retries", basePlaybook([]model.PlaybookNode{{ID: "a", Type: TypeNotify, Retries: 4}}, nil), "retries"},
		{"bad timeout", basePlaybook([]model.PlaybookNode{{ID: "a", Type: TypeNotify, TimeoutSeconds: 121}}, nil), "timeout_seconds"},
		{"edge unknown from", basePlaybook([]model.PlaybookNode{n("a", TypeNotify)}, []model.PlaybookEdge{{From: "x", To: "a"}}), "unknown source"},
		{"edge unknown to", basePlaybook([]model.PlaybookNode{n("a", TypeNotify)}, []model.PlaybookEdge{{From: "a", To: "x"}}), "unknown target"},
		{"self loop", basePlaybook([]model.PlaybookNode{n("a", TypeNotify)}, []model.PlaybookEdge{{From: "a", To: "a"}}), "self-loop"},
		{"duplicate edge", basePlaybook([]model.PlaybookNode{n("a", TypeNotify), n("b", TypeOrder)}, []model.PlaybookEdge{{From: "a", To: "b"}, {From: "a", To: "b"}}), "duplicate edge"},
		{"cycle", basePlaybook([]model.PlaybookNode{n("a", TypeNotify), n("b", TypeOrder), n("c", TypeReplay)}, []model.PlaybookEdge{{From: "a", To: "b"}, {From: "b", To: "c"}, {From: "c", To: "a"}}), "cycle"},
		{"bad trigger type", func() model.Playbook {
			pb := basePlaybook([]model.PlaybookNode{n("a", TypeNotify)}, nil)
			pb.Trigger.EventTypes = []string{"meteor"}
			return pb
		}(), "unknown trigger event type"},
		{"bad trigger severity", func() model.Playbook {
			pb := basePlaybook([]model.PlaybookNode{n("a", TypeNotify)}, nil)
			pb.Trigger.Severities = []string{"apocalyptic"}
			return pb
		}(), "unknown trigger severity"},
		{"bad confidence", func() model.Playbook {
			pb := basePlaybook([]model.PlaybookNode{n("a", TypeNotify)}, nil)
			pb.Trigger.MinConfidence = 1.5
			return pb
		}(), "min_confidence"},
	}
	for _, c := range cases {
		err := Validate(&c.pb)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s: expected error containing %q, got %v", c.name, c.want, err)
		}
	}
}

func TestLevels(t *testing.T) {
	nodes := []model.PlaybookNode{n("a", TypeNotify), n("b", TypeOrder), n("c", TypeOrder), n("d", TypeReplay)}
	edges := []model.PlaybookEdge{{From: "a", To: "b"}, {From: "a", To: "c"}, {From: "b", To: "d"}, {From: "c", To: "d"}}
	levels, err := Levels(nodes, edges)
	if err != nil {
		t.Fatalf("levels: %v", err)
	}
	if len(levels) != 3 || levels[0][0] != "a" || len(levels[1]) != 2 || levels[1][0] != "b" || levels[1][1] != "c" || levels[2][0] != "d" {
		t.Fatalf("unexpected levels: %v", levels)
	}
	// Isolated nodes all live at level 0.
	if lv, _ := Levels([]model.PlaybookNode{n("x", TypeNotify), n("y", TypeOrder)}, nil); len(lv) != 1 || len(lv[0]) != 2 {
		t.Fatalf("isolated nodes should share level 0: %v", lv)
	}
	// A cycle yields an error.
	if _, err := Levels(nodes, []model.PlaybookEdge{{From: "a", To: "b"}, {From: "b", To: "a"}}); err == nil {
		t.Fatal("cycle must error")
	}
	if _, err := Levels(nodes, []model.PlaybookEdge{{From: "a", To: "z"}}); err == nil {
		t.Fatal("unknown node must error")
	}
}

func TestExecuteChainAndOrder(t *testing.T) {
	pb := basePlaybook([]model.PlaybookNode{n("a", TypeNotify), n("b", TypeOrder), n("c", TypeOrder), n("d", TypeReplay)},
		[]model.PlaybookEdge{{From: "a", To: "b"}, {From: "a", To: "c"}, {From: "b", To: "d"}, {From: "c", To: "d"}})
	var mu sync.Mutex
	var calls []string
	exec := func(ctx context.Context, node model.PlaybookNode) (string, error) {
		mu.Lock()
		calls = append(calls, node.ID)
		mu.Unlock()
		return "ok:" + node.ID, nil
	}
	runs := Execute(context.Background(), pb, exec)
	if len(runs) != 4 {
		t.Fatalf("expected 4 node runs, got %d", len(runs))
	}
	for i, id := range []string{"a", "b", "c", "d"} {
		if runs[i].NodeID != id || runs[i].Status != NodeSuccess || runs[i].Output != "ok:"+id || runs[i].Attempts != 1 {
			t.Fatalf("run %d wrong: %+v", i, runs[i])
		}
	}
	if got := RunStatus(runs); got != StatusSuccess {
		t.Fatalf("status = %q", got)
	}
	if len(calls) != 4 || calls[0] != "a" || calls[3] != "d" {
		t.Fatalf("calls out of order: %v", calls)
	}
}

func TestExecuteParallelLevel(t *testing.T) {
	pb := basePlaybook([]model.PlaybookNode{n("a", TypeNotify), n("b", TypeOrder), n("c", TypeOrder)},
		[]model.PlaybookEdge{{From: "a", To: "b"}, {From: "a", To: "c"}})
	var active int32
	var peak int32
	exec := func(ctx context.Context, node model.PlaybookNode) (string, error) {
		if node.ID == "a" {
			return "start", nil
		}
		now := atomic.AddInt32(&active, 1)
		for {
			old := atomic.LoadInt32(&peak)
			if now <= old || atomic.CompareAndSwapInt32(&peak, old, now) {
				break
			}
		}
		time.Sleep(80 * time.Millisecond)
		atomic.AddInt32(&active, -1)
		return "done", nil
	}
	started := time.Now()
	runs := Execute(context.Background(), pb, exec)
	if peak < 2 {
		t.Fatalf("b and c should run in parallel, peak concurrency=%d", peak)
	}
	if elapsed := time.Since(started); elapsed > 200*time.Millisecond {
		t.Fatalf("parallel level took too long: %s", elapsed)
	}
	if RunStatus(runs) != StatusSuccess {
		t.Fatalf("status: %+v", runs)
	}
}

func TestExecuteRetries(t *testing.T) {
	pb := basePlaybook([]model.PlaybookNode{{ID: "a", Type: TypeWebhook, Retries: 2}}, nil)
	var attempts int32
	exec := func(ctx context.Context, node model.PlaybookNode) (string, error) {
		if atomic.AddInt32(&attempts, 1) < 3 {
			return "", errors.New("transient 503")
		}
		return "recovered", nil
	}
	runs := Execute(context.Background(), pb, exec)
	if runs[0].Status != NodeSuccess || runs[0].Attempts != 3 || runs[0].Output != "recovered" {
		t.Fatalf("retry did not recover: %+v", runs[0])
	}
	if RunStatus(runs) != StatusSuccess {
		t.Fatalf("status: %v", RunStatus(runs))
	}

	// Always failing with retries=1 → 2 attempts, failed.
	failPb := basePlaybook([]model.PlaybookNode{{ID: "a", Type: TypeWebhook, Retries: 1}}, nil)
	runs = Execute(context.Background(), failPb, func(ctx context.Context, node model.PlaybookNode) (string, error) {
		return "", errors.New("boom")
	})
	if runs[0].Status != NodeFailed || runs[0].Attempts != 2 || !strings.Contains(runs[0].Error, "boom") {
		t.Fatalf("always-fail wrong: %+v", runs[0])
	}
	if RunStatus(runs) != StatusFailed {
		t.Fatalf("status = %q", RunStatus(runs))
	}
}

func TestContinueOnErrorAndSkip(t *testing.T) {
	// a fails with continue_on_error=true → b still runs; partial.
	pb := basePlaybook([]model.PlaybookNode{{ID: "a", Type: TypeWebhook, ContinueOnError: true}, n("b", TypeOrder)},
		[]model.PlaybookEdge{{From: "a", To: "b"}})
	runs := Execute(context.Background(), pb, func(ctx context.Context, node model.PlaybookNode) (string, error) {
		if node.ID == "a" {
			return "", errors.New("still broken")
		}
		return "b-ran", nil
	})
	if runs[0].Status != NodeFailed || runs[1].Status != NodeSuccess || runs[1].Output != "b-ran" {
		t.Fatalf("continue_on_error not honoured: %+v", runs)
	}
	if RunStatus(runs) != StatusPartial {
		t.Fatalf("status = %q want partial", RunStatus(runs))
	}

	// a fails without continue_on_error → b skipped; another independent c runs.
	pb = basePlaybook([]model.PlaybookNode{n("a", TypeWebhook), n("b", TypeOrder), n("c", TypeReplay)},
		[]model.PlaybookEdge{{From: "a", To: "b"}})
	runs = Execute(context.Background(), pb, func(ctx context.Context, node model.PlaybookNode) (string, error) {
		if node.ID == "a" {
			return "", errors.New("down")
		}
		return "c-ran", nil
	})
	if runs[0].Status != NodeFailed || runs[1].Status != NodeSkipped || runs[2].Status != NodeSuccess {
		t.Fatalf("skip semantics wrong: %+v", runs)
	}
	if runs[1].Error == "" || !strings.Contains(runs[1].Error, "upstream") {
		t.Fatalf("skipped node should explain why: %+v", runs[1])
	}
	if RunStatus(runs) != StatusPartial {
		t.Fatalf("status = %q want partial (c succeeded)", RunStatus(runs))
	}
}

func TestNodeTimeout(t *testing.T) {
	pb := basePlaybook([]model.PlaybookNode{{ID: "slow", Type: TypeWebhook, TimeoutSeconds: 1}}, nil)
	runs := Execute(context.Background(), pb, func(ctx context.Context, node model.PlaybookNode) (string, error) {
		<-ctx.Done()
		return "", ctx.Err()
	})
	if runs[0].Status != NodeFailed || !strings.Contains(runs[0].Error, "deadline exceeded") {
		t.Fatalf("timeout not applied: %+v", runs[0])
	}
	if runs[0].DurationMS < 900 {
		t.Fatalf("timeout fired too early: %+v", runs[0])
	}
}

func TestRunStatus(t *testing.T) {
	all := []model.PlaybookNodeRun{{Status: NodeSuccess}, {Status: NodeSkipped}}
	if got := RunStatus(all); got != StatusSuccess {
		t.Fatalf("all success/skipped should be success, got %q", got)
	}
	mixed := []model.PlaybookNodeRun{{Status: NodeSuccess}, {Status: NodeFailed}}
	if got := RunStatus(mixed); got != StatusPartial {
		t.Fatalf("mixed should be partial, got %q", got)
	}
	bad := []model.PlaybookNodeRun{{Status: NodeFailed}, {Status: NodeSkipped}}
	if got := RunStatus(bad); got != StatusFailed {
		t.Fatalf("all failed should be failed, got %q", got)
	}
	if got := Truncate("abcdef", 3); got != "abc" {
		t.Fatalf("Truncate = %q", got)
	}
	if got := Truncate("ab", 5); got != "ab" {
		t.Fatalf("Truncate short = %q", got)
	}
}
