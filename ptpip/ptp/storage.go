package ptp

import (
	"context"
	"errors"
)

// ErrNoStorage indicates that GetStorageIDs returned an empty list.
var ErrNoStorage = errors.New("ptp: no storage available")

// Storage binds a storage ID to a session, whose Client may change on reconnect.
type Storage struct {
	session *Session
	id      uint32
}

// NewStorage binds id to session.
func NewStorage(session *Session, id uint32) *Storage { return &Storage{session: session, id: id} }

// ID returns the bound storage ID.
func (s *Storage) ID() uint32 { return s.id }

// Info fetches current storage information.
func (s *Storage) Info(ctx context.Context) (*StorageInfo, error) {
	if s.session == nil {
		return nil, errors.New("ptp: storage session unavailable")
	}
	cli := s.session.Client()
	if cli == nil {
		return nil, errors.New("ptp: storage session unavailable")
	}
	return cli.GetStorageInfo(ctx, s.id)
}

// RootHandles fetches only the root-of-store children (parent 0xFFFFFFFF).
func (s *Storage) RootHandles(ctx context.Context) ([]uint32, error) {
	return s.Handles(ctx, 0, ^uint32(0))
}

// Handles fetches handles matching format and parent on this storage.
func (s *Storage) Handles(ctx context.Context, format, parent uint32) ([]uint32, error) {
	if s.session == nil {
		return nil, errors.New("ptp: storage session unavailable")
	}
	cli := s.session.Client()
	if cli == nil {
		return nil, errors.New("ptp: storage session unavailable")
	}
	return cli.GetObjectHandles(ctx, s.id, format, parent)
}

// DefaultStorageID selects the first ID returned by the device, preserving device order.
func (c *Client) DefaultStorageID(ctx context.Context) (uint32, error) {
	ids, err := c.GetStorageIDs(ctx)
	if err != nil {
		return 0, err
	}
	if len(ids) == 0 {
		return 0, ErrNoStorage
	}
	return ids[0], nil
}
