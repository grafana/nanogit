package client

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/grafana/nanogit/log"
	"github.com/grafana/nanogit/metrics"
	"github.com/grafana/nanogit/protocol"
)

// ObjectHandler receives the objects of a streamed fetch.
type ObjectHandler interface {
	// Object is called once per object, in pack order, with deltas already
	// applied. The handler owns obj after the call.
	Object(obj *protocol.PackfileObject) error
	// Base returns an object delivered earlier, so a delta against it can be
	// applied. The stream itself keeps nothing.
	Base(hash string) (*protocol.PackfileObject, bool)
}

func (c *rawClient) FetchStream(ctx context.Context, opts FetchOptions, handler ObjectHandler) error {
	logger := log.FromContext(ctx)
	recorder := metrics.FromContext(ctx)

	pkt, err := c.buildFetchRequest(opts)
	if err != nil {
		return err
	}
	c.logFetchRequest(logger, pkt, opts)

	responseReader, response, err := c.sendFetchRequest(ctx, pkt, opts.MaxResponseBytes)
	var readCount int
	if responseReader != nil {
		defer func() {
			if closeErr := responseReader.Close(); closeErr != nil {
				logger.Error("error closing response reader", "error", closeErr)
			}
			recorder.ObjectsFetched(ctx, metrics.ObjectsFetchedSample{Count: readCount, Bytes: responseReader.n})
		}()
	}
	if err != nil {
		return err
	}

	// Deltas whose base has not arrived yet wait here; git sends bases first, so this is normally empty.
	var waiting []*protocol.PackfileObject
	for {
		obj, err := response.Packfile.ReadObject(ctx)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("reading packfile object %d: %w", readCount+1, err)
		}
		if obj.Object == nil {
			break
		}
		readCount++

		if obj.Object.Type != protocol.ObjectTypeRefDelta {
			if err := handler.Object(obj.Object); err != nil {
				return err
			}
			continue
		}
		delivered, err := c.deliverDelta(ctx, obj.Object, handler)
		if err != nil {
			return err
		}
		if !delivered {
			waiting = append(waiting, obj.Object)
		}
	}

	return c.deliverWaiting(ctx, waiting, handler)
}

// deliverWaiting retries deltas whose base arrived after them, until none is left or none makes progress.
func (c *rawClient) deliverWaiting(ctx context.Context, waiting []*protocol.PackfileObject, handler ObjectHandler) error {
	for len(waiting) > 0 {
		var still []*protocol.PackfileObject
		for _, delta := range waiting {
			delivered, err := c.deliverDelta(ctx, delta, handler)
			if err != nil {
				return err
			}
			if !delivered {
				still = append(still, delta)
			}
		}
		if len(still) == len(waiting) {
			return c.createMissingBasesError(still)
		}
		waiting = still
	}
	return nil
}

// deliverDelta applies delta to its base and hands the result to handler. It
// reports false when the handler does not have the base yet.
func (c *rawClient) deliverDelta(ctx context.Context, delta *protocol.PackfileObject, handler ObjectHandler) (bool, error) {
	if delta.Delta == nil {
		return false, errors.New("ref-delta object without delta data")
	}
	base, ok := handler.Base(delta.Delta.Parent)
	if !ok {
		return false, nil
	}

	data, err := protocol.ApplyDelta(base.Data, delta.Delta)
	if err != nil {
		return false, fmt.Errorf("apply delta on %s: %w", delta.Delta.Parent, err)
	}
	resolvedHash, resolvedType, err := c.inferResolvedObjectType(ctx, data, base)
	if err != nil {
		return false, fmt.Errorf("infer object type: %w", err)
	}
	resolved := &protocol.PackfileObject{Type: resolvedType, Data: data, Hash: resolvedHash}
	if err := resolved.Parse(); err != nil {
		return false, fmt.Errorf("parse resolved object %s: %w", resolvedHash.String(), err)
	}
	return true, handler.Object(resolved)
}
