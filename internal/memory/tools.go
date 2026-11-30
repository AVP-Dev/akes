package memory

import (
	"context"
	"fmt"
	"time"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/tools"
)

// RegisterTools registers memory.search, memory.get, memory.propose, and memory.update in Tool Registry.
func RegisterTools(reg *tools.Registry, store *Store) error {
	if err := reg.Register(tools.Tool{
		Name:        "memory.search",
		Description: "Search long-term memory using bilingual (RU/EN) FTS5 and filters.",
		AccessLevel: domain.AccessRead,
		Timeout:     10 * time.Second,
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"query":      map[string]any{"type": "string", "description": "Search query in Russian or English"},
				"project_id": map[string]any{"type": "string", "description": "Optional project ID filter"},
				"scope":      map[string]any{"type": "string", "enum": []string{"user", "project", "episodic", "decision", "idea", "experience"}},
				"category":   map[string]any{"type": "string"},
				"status":     map[string]any{"type": "string", "enum": []string{"active", "candidate", "superseded", "archived"}},
				"from_time":  map[string]any{"type": "string", "description": "Optional RFC3339 lower bound on updated_at"},
				"to_time":    map[string]any{"type": "string", "description": "Optional RFC3339 upper bound on updated_at"},
				"limit":      map[string]any{"type": "integer"},
			},
		},
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			q, _ := args["query"].(string)
			pid, _ := args["project_id"].(string)
			scope, _ := args["scope"].(string)
			cat, _ := args["category"].(string)
			status, _ := args["status"].(string)
			fromTime, _ := args["from_time"].(string)
			toTime, _ := args["to_time"].(string)
			limit := 10
			if l, ok := args["limit"].(float64); ok && l > 0 {
				limit = int(l)
			}
			return store.Search(ctx, SearchFilter{
				Query:     q,
				ProjectID: pid,
				Scope:     domain.MemoryScope(scope),
				Category:  cat,
				Status:    domain.MemoryStatus(status),
				FromTime:  fromTime,
				ToTime:    toTime,
				Limit:     limit,
			})
		},
	}); err != nil {
		return err
	}

	if err := reg.Register(tools.Tool{
		Name:        "memory.get",
		Description: "Retrieve a memory entry by ID along with its provenance sources.",
		AccessLevel: domain.AccessRead,
		Timeout:     5 * time.Second,
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"id": map[string]any{"type": "string"},
			},
			"required": []string{"id"},
		},
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			return store.Get(ctx, args["id"].(string))
		},
	}); err != nil {
		return err
	}

	if err := reg.Register(tools.Tool{
		Name:        "memory.propose",
		Description: "Propose a candidate memory entry for review. The agent cannot mark a memory as user-confirmed.",
		AccessLevel: domain.AccessPrepare,
		Timeout:     10 * time.Second,
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"scope":            map[string]any{"type": "string", "enum": []string{"user", "project", "episodic", "decision", "idea", "experience"}},
				"project_id":       map[string]any{"type": "string"},
				"category":         map[string]any{"type": "string"},
				"canonical_key":    map[string]any{"type": "string"},
				"title":            map[string]any{"type": "string"},
				"content":          map[string]any{"type": "string"},
				"source_reference": map[string]any{"type": "string"},
				"user_confirmed":   map[string]any{"type": "boolean"},
				"supersede":        map[string]any{"type": "boolean"},
			},
			"required": []string{"scope", "title", "content"},
		},
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			scope := domain.MemoryScope(args["scope"].(string))
			pid, _ := args["project_id"].(string)
			cat, _ := args["category"].(string)
			key, _ := args["canonical_key"].(string)
			ref, _ := args["source_reference"].(string)
			supersede, _ := args["supersede"].(bool)
			keep, uncertain, checkErr := store.ShouldProposeMemory(ctx, args["title"].(string), args["content"].(string))
			if checkErr != nil {
				return nil, checkErr
			}
			if !keep && !uncertain {
				return map[string]any{"status": "filtered", "reason": "decision model classified this as a non-durable memory candidate"}, nil
			}
			relation, match, relationUncertain, relationErr := store.RelateCandidate(ctx, scope, pid, args["title"].(string), args["content"].(string))
			if relationErr != nil {
				// The local classifier is advisory; memory storage remains available if it fails.
				relation, match, relationUncertain = "new", nil, true
			}
			if relation == "duplicate" && !relationUncertain && match != nil && match.ContentHash == ComputeContentHash(args["title"].(string), args["content"].(string)) {
				return map[string]any{"status": "duplicate", "relation": relation, "existing": match}, nil
			}
			status := domain.MemoryStatusCandidate
			src := "agent"
			entry, saveErr := store.Save(ctx, SaveInput{
				Scope:           scope,
				ProjectID:       pid,
				Category:        cat,
				CanonicalKey:    key,
				Title:           args["title"].(string),
				Content:         args["content"].(string),
				Status:          status,
				Source:          src,
				SourceReference: ref,
				Supersede:       supersede,
			})
			if saveErr != nil {
				return nil, saveErr
			}
			return map[string]any{"status": "candidate", "relation": relation, "relation_uncertain": relationUncertain, "entry": entry}, nil
		},
	}); err != nil {
		return err
	}

	if err := reg.Register(tools.Tool{
		Name:        "memory.update",
		Description: "Update an existing memory entry or supersede an outdated decision.",
		AccessLevel: domain.AccessPrepare,
		Timeout:     10 * time.Second,
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"id":       map[string]any{"type": "string"},
				"title":    map[string]any{"type": "string"},
				"content":  map[string]any{"type": "string"},
				"category": map[string]any{"type": "string"},
				"status":   map[string]any{"type": "string", "enum": []string{"active", "candidate", "superseded", "archived"}},
			},
			"required": []string{"id"},
		},
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			id := args["id"].(string)
			title, _ := args["title"].(string)
			content, _ := args["content"].(string)
			cat, _ := args["category"].(string)
			status, _ := args["status"].(string)
			if title == "" && content == "" && cat == "" && status == "" {
				return nil, fmt.Errorf("at least one field to update is required")
			}
			return store.Update(ctx, id, title, content, cat, domain.MemoryStatus(status))
		},
	}); err != nil {
		return err
	}

	if err := reg.Register(tools.Tool{
		Name:        "memory.block_set",
		Description: "Create or update an always-in-context Core Memory Block (e.g. human, persona, server, preferences) so key facts persist across all turns.",
		AccessLevel: domain.AccessPrepare,
		Timeout:     10 * time.Second,
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"label":   map[string]any{"type": "string", "description": "Block label such as human, persona, server, or preferences."},
				"content": map[string]any{"type": "string", "description": "Concise block contents (max 1500 chars)."},
				"mode":    map[string]any{"type": "string", "enum": []string{"replace", "append"}, "description": "Replace existing block or append a new line (default replace)."},
			},
			"required":             []string{"label", "content"},
			"additionalProperties": false,
		},
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			label, _ := args["label"].(string)
			content, _ := args["content"].(string)
			mode, _ := args["mode"].(string)
			return store.SetCoreBlock(ctx, label, content, mode)
		},
	}); err != nil {
		return err
	}

	return reg.Register(tools.Tool{
		Name:        "memory.consolidate",
		Description: "Archive stale unconfirmed candidate memory entries older than N days (default 14) to keep long-term memory clean.",
		AccessLevel: domain.AccessPrepare,
		Timeout:     10 * time.Second,
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"older_than_days": map[string]any{"type": "integer", "description": "Age threshold in days (default 14)."},
			},
			"additionalProperties": false,
		},
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			days := 14
			if v, ok := args["older_than_days"].(float64); ok && v > 0 {
				days = int(v)
			}
			archived, err := store.ConsolidateStaleCandidates(ctx, days)
			if err != nil {
				return nil, err
			}
			return map[string]any{"archived_candidates": archived, "older_than_days": days}, nil
		},
	})
}
