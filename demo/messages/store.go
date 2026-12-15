package main

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/valkey-io/valkey-go"
)

type message struct {
	ID      string    `json:"id"`
	Topic   string    `json:"topic"`
	Content string    `json:"content"`
	Time    time.Time `json:"time"`
}

// store keeps the feed in one Valkey stream shared by all replicas. The stream
// is capped at limit entries; every replica reads it for snapshots and tails it
// for live updates.
type store struct {
	client valkey.Client
	stream string
	limit  int
}

const dedupeTTL = 2 * time.Hour

// addScript appends a delivery unless the same delivery was stored before. A
// replica can store a message and fail to complete it; the redelivered copy
// then finds its key and is not appended again.
var addScript = valkey.NewLuaScript(`
if redis.call('SET', KEYS[1], '1', 'NX', 'EX', ARGV[1]) then
  return redis.call('XADD', KEYS[2], 'MAXLEN', '~', ARGV[2], '*', 'topic', ARGV[3], 'content', ARGV[4], 'time', ARGV[5])
end
return false
`)

// add stores one message. key identifies the delivery (topic, subscription and
// ordering key) and stays stable across redeliveries.
func (s *store) add(ctx context.Context, key, topic string, content []byte, received time.Time) (bool, error) {
	result := addScript.Exec(ctx, s.client,
		[]string{s.stream + ":delivered:" + key, s.stream},
		[]string{strconv.Itoa(int(dedupeTTL.Seconds())), strconv.Itoa(s.limit), topic, string(content), received.UTC().Format(time.RFC3339Nano)})
	if err := result.Error(); err != nil {
		if valkey.IsValkeyNil(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// snapshot returns the stored messages, oldest first, and the stream ID to
// continue tailing from.
func (s *store) snapshot(ctx context.Context) ([]message, string, error) {
	entries, err := s.client.Do(ctx, s.client.B().Xrevrange().Key(s.stream).End("+").Start("-").Count(int64(s.limit)).Build()).AsXRange()
	if err != nil && !valkey.IsValkeyNil(err) {
		return nil, "", err
	}
	messages := make([]message, 0, len(entries))
	for i := len(entries) - 1; i >= 0; i-- {
		messages = append(messages, toMessage(entries[i]))
	}
	last := "0-0"
	if len(entries) > 0 {
		last = entries[0].ID
	}
	return messages, last, nil
}

// next blocks up to wait for messages after the given stream ID.
func (s *store) next(ctx context.Context, after string, wait time.Duration) ([]message, string, error) {
	streams, err := s.client.Do(ctx, s.client.B().Xread().Count(100).Block(wait.Milliseconds()).Streams().Key(s.stream).Id(after).Build()).AsXRead()
	if err != nil {
		if valkey.IsValkeyNil(err) {
			return nil, after, nil
		}
		return nil, after, err
	}
	entries := streams[s.stream]
	messages := make([]message, 0, len(entries))
	for _, entry := range entries {
		messages = append(messages, toMessage(entry))
		after = entry.ID
	}
	return messages, after, nil
}

func (s *store) ping(ctx context.Context) error {
	return s.client.Do(ctx, s.client.B().Ping().Build()).Error()
}

func toMessage(entry valkey.XRangeEntry) message {
	received, _ := time.Parse(time.RFC3339Nano, entry.FieldValues["time"])
	return message{ID: entry.ID, Topic: entry.FieldValues["topic"], Content: entry.FieldValues["content"], Time: received}
}

func deliveryKey(topic, subscription string, sequence uint64) string {
	return fmt.Sprintf("%s:%s:%d", topic, subscription, sequence)
}

var errNoValkey = errors.New("VALKEY_ADDRESS is required")
