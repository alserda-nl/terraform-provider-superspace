package provider

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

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
	byID  map[string]*zoneCopy

	// planLookFailed is set when a plan's look in a zone failed, and ends the looking of later plans.
	planLookFailed atomic.Bool
}

// zoneCopy is one zone as it was read, and the turn of whoever creates in it.
type zoneCopy struct {
	shared[models.Zone]
	// turn holds one create at a time.
	turn chan struct{}
}

func newZones(apiClient *client.Client) *zones {
	return &zones{
		client: apiClient,
		byID:   map[string]*zoneCopy{},
	}
}

// sameZone reports whether two zone names are one zone's: in any case, with or without a dot at the end.
func sameZone(a, b string) bool {
	return strings.EqualFold(strings.TrimSuffix(a, "."), strings.TrimSuffix(b, "."))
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
func (z *zones) zone(zoneID string) *zoneCopy {
	z.mutex.Lock()
	defer z.mutex.Unlock()

	copied, ok := z.byID[zoneID]
	if !ok {
		copied = &zoneCopy{turn: make(chan struct{}, 1)}
		z.byID[zoneID] = copied
	}

	return copied
}

// lockCreates lets one create at a time look in a zone and add to it, and returns what gives the turn back.
// Superspace accepts the same record twice, so two creates at once would both pass the look.
func (z *zones) lockCreates(ctx context.Context, zoneID string) (unlock func(), err error) {
	turn := z.zone(zoneID).turn

	select {
	case turn <- struct{}{}:
		return func() {
			<-turn
		}, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("waiting for another create in the zone: %w", ctx.Err())
	}
}

// put adds record to the zone's copy, or replaces the one with its ID; it does nothing without a copy.
func (z *zones) put(zoneID string, record models.Record) {
	z.zone(zoneID).change(func(zone models.Zone) models.Zone {
		zone.Records = append(without(zone.Records, record.ID), record)

		return zone
	})
}

// remove takes the record out of the zone's copy; it does nothing without a copy.
func (z *zones) remove(zoneID, recordID string) {
	z.zone(zoneID).change(func(zone models.Zone) models.Zone {
		zone.Records = without(zone.Records, recordID)

		return zone
	})
}

// drop forgets the zone's copy, so that the next look reads the zone again.
func (z *zones) drop(zoneID string) {
	z.zone(zoneID).forget()
}

// without returns a copy of records that lacks the one with recordID.
func without(records []models.Record, recordID string) []models.Record {
	return slices.DeleteFunc(slices.Clone(records), func(record models.Record) bool {
		return record.ID == recordID
	})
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

	// A write may have put another read in this one's place.
	if current.err != nil && s.current == current {
		s.current = nil
	}
	close(current.done)
}

// change replaces a kept value with what edit makes of it. A read under way is not kept: its
// answer goes to whoever waits for it, and whoever asks next reads again.
func (s *shared[T]) change(edit func(T) T) {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	if s.current == nil {
		return
	}

	select {
	case <-s.current.done:
		// A new reading, as those who got the old one may still be reading it.
		s.current = &reading[T]{done: s.current.done, value: edit(s.current.value)}
	default:
		s.current = nil
	}
}

// forget drops the kept value or the read under way.
func (s *shared[T]) forget() {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	s.current = nil
}
