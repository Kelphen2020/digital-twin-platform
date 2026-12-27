// Package playbook validates and executes alarm-linkage playbooks: a trigger
// plus a small JSON DAG of actions (P59.0).
//
// Execution semantics:
//   - nodes are grouped into topological levels; all nodes in one level run
//     concurrently, a level starts only after the previous one finished;
//   - a node retries up to Retries extra times (small backoff) and has a
//     per-attempt timeout;
//   - if a node fails and ContinueOnError is false, every downstream node is
//     skipped (other independent branches still run);
//   - run status: success (no failures), partial (some failed), failed (no
//     node succeeded).
package playbook

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"digital-twin-platform/api/internal/model"
)

// Node types understood by the API executor.
const (
	TypeNotify  = "notify"
	TypeWebhook = "webhook"
	TypeOrder   = "order"
	TypeReplay  = "replay"
)

// NodeTypes lists every supported action type.
var NodeTypes = map[string]bool{TypeNotify: true, TypeWebhook: true, TypeOrder: true, TypeReplay: true}

// Node/run statuses.
const (
	StatusSuccess      = "success"
	StatusFailed       = "failed"
	StatusPartial      = "partial"
	NodeSuccess        = "success"
	NodeFailed         = "failed"
	NodeSkipped        = "skipped"
	MaxNodes           = 32
	MaxEdges           = 64
	MaxRetries         = 3
	MaxTimeoutSeconds  = 120
	DefaultTimeoutSecs = 10
)

// Executor runs one node and returns a short human-readable output summary.
type Executor func(ctx context.Context, node model.PlaybookNode) (string, error)

// Validate checks a playbook definition and normalises whitespace/names.
func Validate(pb *model.Playbook) error {
	pb.Name = strings.TrimSpace(pb.Name)
	if pb.Name == "" {
		return errors.New("name is required")
	}
	if len([]rune(pb.Name)) > 80 {
		return errors.New("name must be at most 80 characters")
	}
	if len([]rune(pb.Description)) > 500 {
		return errors.New("description must be at most 500 characters")
	}
	if len(pb.Nodes) == 0 {
		return errors.New("at least one action node is required")
	}
	if len(pb.Nodes) > MaxNodes {
		return fmt.Errorf("at most %d nodes are supported", MaxNodes)
	}
	ids := make(map[string]bool, len(pb.Nodes))
	for i := range pb.Nodes {
		node := &pb.Nodes[i]
		node.ID = strings.TrimSpace(node.ID)
		node.Type = strings.TrimSpace(node.Type)
		node.Name = strings.TrimSpace(node.Name)
		if node.ID == "" {
			return fmt.Errorf("node %d: id is required", i+1)
		}
		if ids[node.ID] {
			return fmt.Errorf("duplicate node id %q", node.ID)
		}
		ids[node.ID] = true
		if !NodeTypes[node.Type] {
			return fmt.Errorf("node %q: unsupported type %q (expected notify, webhook, order or replay)", node.ID, node.Type)
		}
		if node.Retries < 0 || node.Retries > MaxRetries {
			return fmt.Errorf("node %q: retries must be within [0,%d]", node.ID, MaxRetries)
		}
		if node.TimeoutSeconds < 0 || node.TimeoutSeconds > MaxTimeoutSeconds {
			return fmt.Errorf("node %q: timeout_seconds must be within [0,%d]", node.ID, MaxTimeoutSeconds)
		}
		if node.Name == "" {
			node.Name = node.Type
		}
	}
	if len(pb.Edges) > MaxEdges {
		return fmt.Errorf("at most %d edges are supported", MaxEdges)
	}
	seenEdges := make(map[string]bool, len(pb.Edges))
	for i := range pb.Edges {
		edge := &pb.Edges[i]
		edge.From = strings.TrimSpace(edge.From)
		edge.To = strings.TrimSpace(edge.To)
		if !ids[edge.From] {
			return fmt.Errorf("edge %d: unknown source node %q", i+1, edge.From)
		}
		if !ids[edge.To] {
			return fmt.Errorf("edge %d: unknown target node %q", i+1, edge.To)
		}
		if edge.From == edge.To {
			return fmt.Errorf("edge %d: self-loop on %q", i+1, edge.From)
		}
		key := edge.From + "\\x00" + edge.To
		if seenEdges[key] {
			return fmt.Errorf("duplicate edge %s -> %s", edge.From, edge.To)
		}
		seenEdges[key] = true
	}
	if _, err := Levels(pb.Nodes, pb.Edges); err != nil {
		return err
	}
	// Trigger validation.
	validTypes := map[string]bool{"person": true, "vehicle": true, "intrusion": true, "smoke": true, "no_helmet": true, "other": true}
	for _, eventType := range pb.Trigger.EventTypes {
		if !validTypes[eventType] {
			return fmt.Errorf("unknown trigger event type %q", eventType)
		}
	}
	validSeverities := map[string]bool{"info": true, "warn": true, "critical": true}
	for _, severity := range pb.Trigger.Severities {
		if !validSeverities[severity] {
			return fmt.Errorf("unknown trigger severity %q", severity)
		}
	}
	if pb.Trigger.MinConfidence < 0 || pb.Trigger.MinConfidence > 1 {
		return errors.New("trigger min_confidence must be within [0,1]")
	}
	if pb.Nodes == nil {
		pb.Nodes = []model.PlaybookNode{}
	}
	if pb.Edges == nil {
		pb.Edges = []model.PlaybookEdge{}
	}
	return nil
}

// Levels groups node ids into topological levels (Kahn). Nodes in a level have
// no dependencies among themselves and may run in parallel. IDs within a level
// keep their definition order so output is deterministic.
func Levels(nodes []model.PlaybookNode, edges []model.PlaybookEdge) ([][]string, error) {
	order := make(map[string]int, len(nodes))
	for i, node := range nodes {
		order[node.ID] = i
	}
	indegree := make(map[string]int, len(nodes))
	for _, node := range nodes {
		indegree[node.ID] = 0
	}
	outgoing := make(map[string][]string, len(nodes))
	for _, edge := range edges {
		if _, ok := indegree[edge.From]; !ok {
			return nil, fmt.Errorf("edge references unknown node %q", edge.From)
		}
		if _, ok := indegree[edge.To]; !ok {
			return nil, fmt.Errorf("edge references unknown node %q", edge.To)
		}
		outgoing[edge.From] = append(outgoing[edge.From], edge.To)
		indegree[edge.To]++
	}
	current := make([]string, 0, len(nodes))
	for _, node := range nodes {
		if indegree[node.ID] == 0 {
			current = append(current, node.ID)
		}
	}
	levels := make([][]string, 0, 4)
	visited := 0
	for len(current) > 0 {
		sort.SliceStable(current, func(i, j int) bool { return order[current[i]] < order[current[j]] })
		levels = append(levels, current)
		visited += len(current)
		next := make([]string, 0, len(current))
		for _, id := range current {
			for _, target := range outgoing[id] {
				indegree[target]--
				if indegree[target] == 0 {
					next = append(next, target)
				}
			}
		}
		current = next
	}
	if visited != len(nodes) {
		return nil, errors.New("playbook edges contain a cycle")
	}
	return levels, nil
}

// Execute runs the DAG and returns one result per node in the playbook's node
// order. The executor is called with a per-attempt timeout context.
func Execute(ctx context.Context, pb model.Playbook, exec Executor) []model.PlaybookNodeRun {
	index := make(map[string]int, len(pb.Nodes))
	for i, node := range pb.Nodes {
		index[node.ID] = i
	}
	runs := make([]model.PlaybookNodeRun, len(pb.Nodes))
	for i, node := range pb.Nodes {
		runs[i] = model.PlaybookNodeRun{NodeID: node.ID, Type: node.Type, Name: node.Name, Status: "pending"}
	}
	levels, err := Levels(pb.Nodes, pb.Edges)
	if err != nil {
		for i := range runs {
			runs[i].Status = NodeFailed
			runs[i].Attempts = 1
			runs[i].Error = err.Error()
		}
		return runs
	}
	predecessors := make(map[string][]string, len(pb.Nodes))
	for _, edge := range pb.Edges {
		predecessors[edge.To] = append(predecessors[edge.To], edge.From)
	}
	// hardFailed is only written during a level and read after wg.Wait(), so
	// the race detector is satisfied without extra locking.
	hardFailed := make([]bool, len(pb.Nodes))

	for _, level := range levels {
		var wg sync.WaitGroup
		for _, id := range level {
			wg.Add(1)
			go func(id string) {
				defer wg.Done()
				idx := index[id]
				node := pb.Nodes[idx]
				run := &runs[idx]
				for _, predecessor := range predecessors[id] {
					if pIdx, ok := index[predecessor]; ok && hardFailed[pIdx] {
						run.Status = NodeSkipped
						run.Error = "upstream node " + predecessor + " failed"
						return
					}
				}
				attempts := 1 + node.Retries
				if attempts < 1 {
					attempts = 1
				}
				timeout := time.Duration(node.TimeoutSeconds) * time.Second
				if timeout <= 0 {
					timeout = DefaultTimeoutSecs * time.Second
				}
				started := time.Now()
				var lastErr error
				for attempt := 1; attempt <= attempts; attempt++ {
					attemptCtx, cancel := context.WithTimeout(ctx, timeout)
					output, err := exec(attemptCtx, node)
					cancel()
					run.Attempts = attempt
					if err == nil {
						run.Output = output
						lastErr = nil
						break
					}
					lastErr = err
					if ctx.Err() != nil {
						break
					}
					if attempt < attempts {
						select {
						case <-ctx.Done():
						case <-time.After(time.Duration(attempt) * 20 * time.Millisecond):
						}
					}
				}
				run.DurationMS = time.Since(started).Milliseconds()
				if lastErr == nil {
					run.Status = NodeSuccess
				} else {
					run.Status = NodeFailed
					run.Error = Truncate(lastErr.Error(), 300)
					if !node.ContinueOnError {
						hardFailed[idx] = true
					}
				}
			}(id)
		}
		wg.Wait()
	}
	return runs
}

// RunStatus derives the run status from node results.
func RunStatus(runs []model.PlaybookNodeRun) string {
	success, failed := 0, 0
	for _, run := range runs {
		switch run.Status {
		case NodeSuccess:
			success++
		case NodeFailed:
			failed++
		}
	}
	switch {
	case failed == 0:
		return StatusSuccess
	case success > 0:
		return StatusPartial
	default:
		return StatusFailed
	}
}

// Truncate shortens a string to at most n runes for error/output fields.
func Truncate(value string, n int) string {
	runes := []rune(value)
	if len(runes) <= n {
		return value
	}
	return string(runes[:n])
}
