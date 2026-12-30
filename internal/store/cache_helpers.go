package store

import (
	"context"
	"database/sql"
	"errors"

	"oddparts.dev/ptpdrop/ptpip/ptp"
)

// CachedObjectsForCamera loads cached card objects using the last serial recorded in camera_state.
func (s *Store) CachedObjectsForCamera(ctx context.Context, cameraName string) (map[uint32]ptp.ObjectInfo, error) {
	var serial string
	err := s.db.QueryRowContext(ctx, `SELECT camera_serial FROM camera_state WHERE camera_name = ?`, cameraName).Scan(&serial)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	if serial == "" {
		return nil, nil
	}
	return s.LoadObjectCache(ctx, serial)
}
