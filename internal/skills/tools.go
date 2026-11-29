package skills

import (
	"context"
	"time"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/tools"
)

// RegisterTools registers skill.list, skill.view, skill.save, and skill.archive in the Tool Registry.
func RegisterTools(reg *tools.Registry, store *Store) error {
	if err := reg.Register(tools.Tool{
		Name:        "skill.list",
		Description: "List active procedural skills for the current user and optional project.",
		AccessLevel: domain.AccessRead,
		Timeout:     10 * time.Second,
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"project_id": map[string]any{"type": "string"},
				"limit":      map[string]any{"type": "integer"},
			},
		},
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			pid, _ := args["project_id"].(string)
			limit := 25
			if l, ok := args["limit"].(float64); ok && l > 0 {
				limit = int(l)
			}
			list, err := store.List(ctx, pid, limit)
			if err != nil {
				return nil, err
			}
			type item struct {
				ID          string `json:"id"`
				ProjectID   string `json:"project_id,omitempty"`
				Name        string `json:"name"`
				Description string `json:"description"`
				Version     int    `json:"version"`
			}
			out := make([]item, 0, len(list))
			for _, sk := range list {
				out = append(out, item{
					ID:          sk.ID,
					ProjectID:   sk.ProjectID,
					Name:        sk.Name,
					Description: sk.Description,
					Version:     sk.Version,
				})
			}
			return map[string]any{"skills": out, "count": len(out)}, nil
		},
	}); err != nil {
		return err
	}

	if err := reg.Register(tools.Tool{
		Name:        "skill.view",
		Description: "View the full procedural content of a skill by ID or name.",
		AccessLevel: domain.AccessRead,
		Timeout:     10 * time.Second,
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"id_or_name": map[string]any{"type": "string"},
				"project_id": map[string]any{"type": "string"},
			},
			"required": []string{"id_or_name"},
		},
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			key, _ := args["id_or_name"].(string)
			pid, _ := args["project_id"].(string)
			return store.Get(ctx, key, pid)
		},
	}); err != nil {
		return err
	}

	if err := reg.Register(tools.Tool{
		Name:        "skill.save",
		Description: "Create or update a versioned procedural skill (how-to guide) for future reuse.",
		AccessLevel: domain.AccessPrepare,
		Timeout:     10 * time.Second,
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"project_id":  map[string]any{"type": "string"},
				"name":        map[string]any{"type": "string"},
				"description": map[string]any{"type": "string"},
				"content":     map[string]any{"type": "string"},
				"change_note": map[string]any{"type": "string"},
			},
			"required": []string{"name", "description", "content"},
		},
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			pid, _ := args["project_id"].(string)
			name, _ := args["name"].(string)
			desc, _ := args["description"].(string)
			content, _ := args["content"].(string)
			note, _ := args["change_note"].(string)
			return store.Save(ctx, SaveInput{
				ProjectID:   pid,
				Name:        name,
				Description: desc,
				Content:     content,
				Source:      "agent",
				ChangeNote:  note,
			})
		},
	}); err != nil {
		return err
	}

	return reg.Register(tools.Tool{
		Name:        "skill.archive",
		Description: "Archive an obsolete or superseded skill by ID or name.",
		AccessLevel: domain.AccessPrepare,
		Timeout:     10 * time.Second,
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"id_or_name": map[string]any{"type": "string"},
			},
			"required": []string{"id_or_name"},
		},
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			key, _ := args["id_or_name"].(string)
			if err := store.Archive(ctx, key); err != nil {
				return nil, err
			}
			return map[string]any{"archived": key}, nil
		},
	})
}
