package main

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"demo/messages/internal/telemetry"

	"github.com/valkey-io/valkey-go"
)

// testStore connects to the Valkey at VALKEY_TEST_ADDRESS, for example
// `docker run --rm -p 6379:6379 valkey/valkey:9.2.1-alpine` with
// VALKEY_TEST_ADDRESS=localhost:6379. Each test uses its own stream.
func testStore(t *testing.T, limit int) *store {
	t.Helper()
	address := os.Getenv("VALKEY_TEST_ADDRESS")
	if address == "" {
		t.Skip("VALKEY_TEST_ADDRESS not set")
	}
	client, err := valkey.NewClient(valkey.ClientOption{InitAddress: []string{address}, DisableCache: true})
	if err != nil {
		t.Fatal(err)
	}
	stream := "test:" + strings.ReplaceAll(t.Name(), "/", "-") + ":" + strconv.FormatInt(time.Now().UnixNano(), 10)
	t.Cleanup(func() {
		ctx := context.Background()
		keys, _ := client.Do(ctx, client.B().Keys().Pattern(stream+"*").Build()).AsStrSlice()
		if len(keys) > 0 {
			client.Do(ctx, client.B().Del().Key(keys...).Build())
		}
		client.Close()
	})
	return &store{client: client, stream: stream, limit: limit}
}

func TestStoreSkipsRedeliveries(t *testing.T) {
	s := testStore(t, 100)
	ctx := context.Background()
	now := time.Now()
	for i, content := range []string{"first", "first", "second"} {
		key := deliveryKey("customer", "messages", uint64(i/2+1))
		if _, err := s.add(ctx, key, "customer", []byte(content), now); err != nil {
			t.Fatal(err)
		}
	}
	messages, last, err := s.snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 2 || messages[0].Content != "first" || messages[1].Content != "second" {
		t.Fatalf("unexpected snapshot: %+v", messages)
	}
	if last != messages[1].ID || messages[0].Topic != "customer" || !messages[0].Time.Equal(now.UTC()) {
		t.Fatalf("unexpected metadata: last=%s %+v", last, messages)
	}
}

func TestStoreCapsHistory(t *testing.T) {
	s := testStore(t, 5)
	ctx := context.Background()
	for i := 0; i < 500; i++ {
		if _, err := s.add(ctx, deliveryKey("order", "messages", uint64(i)), "order", []byte(strconv.Itoa(i)), time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	messages, _, err := s.snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 5 || messages[4].Content != "499" {
		t.Fatalf("snapshot should hold the newest 5 messages: %+v", messages)
	}
}

func TestEventsStreamSnapshotAndLiveUpdates(t *testing.T) {
	s := testStore(t, 100)
	ctx := context.Background()
	const payload = `{"specversion":"1.0","id":"event-123","source":"urn:democomp:customer","type":"com.democomp.customer.created.v1","data":{"nested":["<script>alert(1)</script>",null,42]}}`
	if _, err := s.add(ctx, deliveryKey("customer", "messages", 1), "customer", []byte(payload), time.Now()); err != nil {
		t.Fatal(err)
	}
	f := &feed{store: s, pollWait: 200 * time.Millisecond}
	f.connected.Store(true)
	server := httptest.NewServer(telemetry.Handler(routes(f, "/messages/api")))
	defer server.Close()

	requestCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	request, _ := http.NewRequestWithContext(requestCtx, http.MethodGet, server.URL+"/messages/api/events", nil)
	stream, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Body.Close()
	scanner := bufio.NewScanner(stream.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	read := func() update {
		t.Helper()
		if !scanner.Scan() {
			t.Fatalf("stream ended: %v", scanner.Err())
		}
		var result update
		if err := json.Unmarshal([]byte(strings.TrimPrefix(scanner.Text(), "data: ")), &result); err != nil {
			t.Fatal(err)
		}
		if !scanner.Scan() || scanner.Text() != "" {
			t.Fatal("missing event separator")
		}
		return result
	}
	snapshot := read()
	if snapshot.Type != "snapshot" || !snapshot.Connected || len(snapshot.Messages) != 1 || snapshot.Messages[0].Content != payload {
		t.Fatalf("unexpected snapshot: %+v", snapshot)
	}
	// Another replica stores the next message; this stream picks it up.
	if _, err := s.add(ctx, deliveryKey("customer", "messages", 2), "customer", []byte("after"), time.Now()); err != nil {
		t.Fatal(err)
	}
	live := read()
	if live.Type != "message" || live.Message.Content != "after" {
		t.Fatalf("unexpected live event: %+v", live)
	}
	f.connected.Store(false)
	status := read()
	if status.Type != "status" || status.Connected {
		t.Fatalf("expected disconnected status: %+v", status)
	}

	response, err := http.Get(server.URL + "/messages/api/messages")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var listed []message
	if err := json.NewDecoder(response.Body).Decode(&listed); err != nil || len(listed) != 2 {
		t.Fatalf("unexpected message list: %v %+v", err, listed)
	}
}

func TestDeliveryKeyIdentifiesSubscriptionDelivery(t *testing.T) {
	if deliveryKey("order", "messages", 42) == deliveryKey("order", "other", 42) {
		t.Fatal("delivery keys of different subscriptions must differ")
	}
}
