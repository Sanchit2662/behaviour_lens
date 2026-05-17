// Package pubsub wraps Redis pub/sub to let multiple backend instances
// share a single pattern broadcast stream.
//
// Flow:
//
//	Consumer detects pattern
//	    → Publish("bl:patterns", pattern)  → Redis
//	                                            ↓
//	                  All instances subscribe → hub.BroadcastPattern(pattern)
//
// If Redis is not configured the server falls back to direct in-process
// broadcasting — no behaviour change for single-instance deployments.
package pubsub

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/redis/go-redis/v9"
)

const (
	ChannelPatterns = "bl:patterns"
)

// Client owns a single Redis connection pool used for both publish and subscribe.
type Client struct {
	rdb *redis.Client
}

// New parses redisURL (e.g. "redis://localhost:6379" or "redis://:password@host:6379/0"),
// pings the server, and returns a ready Client.
func New(ctx context.Context, redisURL string) (*Client, error) {
	opts, err := redis.ParseURL(redisURL)
	if err != nil {
		// Fall back: treat the value as a plain host:port address.
		opts = &redis.Options{Addr: redisURL}
	}

	rdb := redis.NewClient(opts)
	if err := rdb.Ping(ctx).Err(); err != nil {
		rdb.Close()
		return nil, fmt.Errorf("redis: ping: %w", err)
	}
	return &Client{rdb: rdb}, nil
}

// Close releases the connection pool.
func (c *Client) Close() {
	c.rdb.Close()
}

// Ping checks whether the Redis server is reachable.
func (c *Client) Ping(ctx context.Context) error {
	return c.rdb.Ping(ctx).Err()
}

// Publish serialises v as JSON and sends it to the named channel.
func (c *Client) Publish(ctx context.Context, channel string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return c.rdb.Publish(ctx, channel, data).Err()
}

// Subscribe runs fn in a background goroutine for every message received on channel.
// The goroutine exits when ctx is cancelled.
func (c *Client) Subscribe(ctx context.Context, channel string, fn func([]byte)) {
	go func() {
		sub := c.rdb.Subscribe(ctx, channel)
		defer sub.Close()

		ch := sub.Channel()
		for {
			select {
			case <-ctx.Done():
				return
			case msg, ok := <-ch:
				if !ok {
					return
				}
				fn([]byte(msg.Payload))
			}
		}
	}()
}
