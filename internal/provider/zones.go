package provider

import (
	"context"
	"fmt"
	"slices"
	"sync"

	"github.com/alserda-nl/go-superspace/client"
	"github.com/alserda-nl/go-superspace/models"
)

// zones keeps the zone list and each zone that was read for as long as the provider runs, so that
// a plan of many records reads each zone once and stays under Superspace's request limit.
type zones struct {
	client *client.Client
	list   shared[[]models.Zone]

	// mutex guards byID.
	mutex sync.Mutex
	byID  map[string]*shared[models.Zone]
}

func newZones(apiClient *client.Client) *zones {
	return &zones{client: apiClient, byID: map[string]*shared[models.Zone]{}}
}

// byName returns the zone called name from the list read once, as client.ZoneByName picks it.
func (z *zones) byName(ctx context.Context, name string) (models.Zone, error) {
	listed, err := z.list.get(ctx, z.client.Zones.List)
	if err != nil {
		return models.Zone{}, err
	}

	found, err := client.ZoneByName(listed, name)
	if err != nil {
		return models.Zone{}, err
	}

	return *found, nil
}

// read returns the zone with its name servers and a copy of its records, from one read of the zone.
func (z *zones) read(ctx context.Context, zoneID string) (models.Zone, error) {
	zone, err := z.zone(zoneID).get(ctx, func(ctx context.Context) (models.Zone, error) {
		got, err := z.client.Zones.Get(ctx, zoneID)
		if err != nil {
			return models.Zone{}, err
		}

		return *got, nil
	})
	zone.Records = slices.Clone(zone.Records)

	return zone, err
}

// readByName returns the zone called name with its records, from the list and one read of the zone.
func (z *zones) readByName(ctx context.Context, name string) (models.Zone, error) {
	listed, err := z.byName(ctx, name)
	if err != nil {
		return models.Zone{}, err
	}

	return z.read(ctx, listed.ID)
}

// zone returns the copy of one zone, empty when nobody asked for it yet.
func (z *zones) zone(zoneID string) *shared[models.Zone] {
	z.mutex.Lock()
	defer z.mutex.Unlock()

	copied, ok := z.byID[zoneID]
	if !ok {
		copied = &shared[models.Zone]{}
		z.byID[zoneID] = copied
	}

	return copied
}

// shared is one value that is read once for everyone who asks. A failed read is not kept.
type shared[T any] struct {
	// mutex guards current.
	mutex sync.Mutex
	// current is the read under way or the one that succeeded, nil before the first and after a failure.
	current *reading[T]
}

// reading is one read and, once done is closed, its answer.
type reading[T any] struct {
	done  chan struct{}
	value T
	err   error
	// abandoned is set when the read failed and the context of whoever asked had ended.
	abandoned bool
}

// get returns the value, calling read when no read is under way or kept. It waits no longer than ctx.
func (s *shared[T]) get(ctx context.Context, read func(context.Context) (T, error)) (T, error) {
	for {
		s.mutex.Lock()
		current := s.current
		asks := current == nil
		if asks {
			current = &reading[T]{done: make(chan struct{})}
			s.current = current
		}
		s.mutex.Unlock()

		if asks {
			s.ask(ctx, current, read)
			return current.value, current.err
		}

		select {
		case <-current.done:
		case <-ctx.Done():
			var none T
			return none, fmt.Errorf("waiting for a read that another resource started: %w", ctx.Err())
		}

		// The asker's ended context is not this caller's error, so it asks again.
		if current.abandoned && ctx.Err() == nil {
			continue
		}

		return current.value, current.err
	}
}

// ask runs read, gives its answer to whoever waits for current, and forgets a failure.
func (s *shared[T]) ask(ctx context.Context, current *reading[T], read func(context.Context) (T, error)) {
	current.value, current.err = read(ctx)
	current.abandoned = current.err != nil && ctx.Err() != nil

	s.mutex.Lock()
	defer s.mutex.Unlock()

	if current.err != nil {
		s.current = nil
	}
	close(current.done)
}
