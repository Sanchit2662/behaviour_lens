package db

import (
	"context"

	"behaviourlens/internal/models"
)

// InsertPattern writes a newly detected pattern to the database.
func (s *Store) InsertPattern(ctx context.Context, p models.Pattern) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO patterns
			(pattern_id, user_id, type, page, severity, explanation, detected_at, resolved)
		VALUES
			($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT (pattern_id) DO NOTHING
	`,
		p.PatternID, p.UserID, p.Type, p.Page,
		p.Severity, p.Explanation, p.DetectedAt, p.Resolved,
	)
	return err
}

// UpdateResolved flips resolved = true for the given pattern ID.
func (s *Store) UpdateResolved(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx,
		`UPDATE patterns SET resolved = TRUE WHERE pattern_id = $1`, id,
	)
	return err
}

// LoadPatterns returns the most recent `limit` patterns, oldest first
// (so the caller can append them into the in-memory slice in order).
func (s *Store) LoadPatterns(ctx context.Context, limit int) ([]models.Pattern, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT pattern_id, user_id, type, page, severity, explanation, detected_at, resolved
		FROM patterns
		ORDER BY detected_at DESC
		LIMIT $1
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []models.Pattern
	for rows.Next() {
		var p models.Pattern
		if err := rows.Scan(
			&p.PatternID, &p.UserID, &p.Type, &p.Page,
			&p.Severity, &p.Explanation, &p.DetectedAt, &p.Resolved,
		); err != nil {
			return nil, err
		}
		out = append(out, p)
	}

	// Reverse so the slice is oldest-first (matches in-memory append order).
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}

	return out, rows.Err()
}
