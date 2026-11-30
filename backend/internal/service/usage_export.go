package service

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
)

var ErrInvalidUsageExportCursor = errors.New("invalid usage export cursor")

// UsageExportRepository is optional so existing repositories and test doubles stay compatible.
type UsageExportRepository interface {
	ExportUsageLogs(context.Context, UsageExportQuery, usagestats.UsageLogFilters) (*UsageExportBatch, error)
}

type UsageExportParams struct {
	PageSize  int
	SortBy    string
	SortOrder string
	Cursor    string
}

type UsageExportPosition struct {
	ID        int64     `json:"id"`
	CreatedAt time.Time `json:"created_at"`
	Model     string    `json:"model"`
}

type UsageExportQuery struct {
	PageSize    int
	SortBy      string
	SortOrder   string
	HighWaterID int64
	After       *UsageExportPosition
}

type UsageExportBatch struct {
	Items       []UsageLog
	Total       *int64
	HighWaterID int64
	HasMore     bool
	Last        UsageExportPosition
	NextCursor  string
}

type usageExportCursor struct {
	Version     int                 `json:"v"`
	FilterHash  string              `json:"filter_hash"`
	HighWaterID int64               `json:"high_water_id"`
	After       UsageExportPosition `json:"after"`
}

func (s *UsageService) ExportWithFilters(ctx context.Context, params UsageExportParams, filters usagestats.UsageLogFilters) (*UsageExportBatch, error) {
	query := UsageExportQuery{PageSize: params.PageSize, SortBy: strings.ToLower(strings.TrimSpace(params.SortBy)), SortOrder: pagination.NormalizeSortOrder(params.SortOrder, pagination.SortOrderDesc)}
	switch query.SortBy {
	case "model", "created_at":
	default:
		query.SortBy = "id"
	}
	if query.PageSize < 1 {
		query.PageSize = 100
	}
	if query.PageSize > 1000 {
		query.PageSize = 1000
	}
	filters.ExactTotal = false
	// Bind the cursor to the effective query; it is an opaque continuation, not an authorization token.
	binding, err := json.Marshal(struct {
		Filters   usagestats.UsageLogFilters
		SortBy    string
		SortOrder string
	}{filters, query.SortBy, query.SortOrder})
	if err != nil {
		return nil, fmt.Errorf("encode usage export filters: %w", err)
	}
	hash := sha256.Sum256(binding)
	filterHash := hex.EncodeToString(hash[:])
	if params.Cursor != "" {
		if len(params.Cursor) > 16384 {
			return nil, ErrInvalidUsageExportCursor
		}
		raw, err := base64.RawURLEncoding.DecodeString(params.Cursor)
		if err != nil {
			return nil, ErrInvalidUsageExportCursor
		}
		var cursor usageExportCursor
		if err := json.Unmarshal(raw, &cursor); err != nil || cursor.Version != 1 || cursor.FilterHash != filterHash || cursor.HighWaterID < 1 || cursor.After.ID < 1 || cursor.After.ID > cursor.HighWaterID || (query.SortBy == "created_at" && cursor.After.CreatedAt.IsZero()) {
			return nil, ErrInvalidUsageExportCursor
		}
		if query.SortBy == "model" {
			// An empty model key is valid, but an omitted or null key is not.
			var position struct {
				After struct {
					Model *string `json:"model"`
				} `json:"after"`
			}
			if err := json.Unmarshal(raw, &position); err != nil || position.After.Model == nil {
				return nil, ErrInvalidUsageExportCursor
			}
		}
		query.HighWaterID = cursor.HighWaterID
		query.After = &cursor.After
	}
	repo, ok := s.usageRepo.(UsageExportRepository)
	if !ok {
		return nil, errors.New("usage repository does not support cursor export")
	}
	batch, err := repo.ExportUsageLogs(ctx, query, filters)
	if err != nil {
		return nil, fmt.Errorf("export usage logs: %w", err)
	}
	if batch.HasMore && len(batch.Items) > 0 {
		raw, err := json.Marshal(usageExportCursor{Version: 1, FilterHash: filterHash, HighWaterID: batch.HighWaterID, After: batch.Last})
		if err != nil {
			return nil, fmt.Errorf("encode usage export cursor: %w", err)
		}
		batch.NextCursor = base64.RawURLEncoding.EncodeToString(raw)
	}
	return batch, nil
}
