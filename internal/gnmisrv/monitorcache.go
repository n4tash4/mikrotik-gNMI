package gnmisrv

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/n4tash4/mikrotik-gNMI/internal/model"
)

const monitorCacheMax = 512

// monitorCache keeps the answers of "<resource>/monitor" commands for a short
// time. Each answer is kept per caller: the key includes the user and a hash of
// the password, so a cached answer never goes to someone else. Calls that are
// identical and in flight at the same time share one request to the device.
type monitorCache struct {
	ttl time.Duration
	now func() time.Time

	mu    sync.Mutex
	items map[string]*monitorItem
	order []string // oldest first
}

type monitorItem struct {
	done chan struct{}
	at   time.Time
	rows []model.Row
	err  error
}

func newMonitorCache(ttl time.Duration) *monitorCache {
	return &monitorCache{ttl: ttl, now: time.Now, items: map[string]*monitorItem{}}
}

func monitorKey(target, user, pass, command string, args map[string]any) string {
	sum := sha256.Sum256([]byte(pass))
	a, _ := json.Marshal(args) // map keys are sorted
	return strings.Join([]string{target, user, hex.EncodeToString(sum[:]), command, string(a)}, "\x00")
}

// do returns the cached answer for key, or runs call and keeps its answer.
// Errors are not kept.
func (c *monitorCache) do(ctx context.Context, key string, call func() ([]model.Row, error)) ([]model.Row, error) {
	c.mu.Lock()
	if it, ok := c.items[key]; ok {
		select {
		case <-it.done:
			if it.err == nil && c.now().Sub(it.at) < c.ttl {
				c.mu.Unlock()
				return copyRows(it.rows), nil
			}
		default: // in flight
			c.mu.Unlock()
			select {
			case <-it.done:
				return copyRows(it.rows), it.err
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		c.drop(key)
	}
	it := &monitorItem{done: make(chan struct{})}
	c.items[key] = it
	c.order = append(c.order, key)
	for len(c.order) > monitorCacheMax {
		delete(c.items, c.order[0])
		c.order = c.order[1:]
	}
	c.mu.Unlock()

	rows, err := call()

	c.mu.Lock()
	it.rows, it.err, it.at = rows, err, c.now()
	if err != nil && c.items[key] == it {
		c.drop(key)
	}
	c.mu.Unlock()
	close(it.done)
	return copyRows(rows), err
}

// drop removes key. The caller holds mu.
func (c *monitorCache) drop(key string) {
	delete(c.items, key)
	for i, k := range c.order {
		if k == key {
			c.order = append(c.order[:i], c.order[i+1:]...)
			return
		}
	}
}

func copyRows(rows []model.Row) []model.Row {
	out := make([]model.Row, len(rows))
	for i, r := range rows {
		out[i] = make(model.Row, len(r))
		for k, v := range r {
			out[i][k] = v
		}
	}
	return out
}

// cachedDevice is a device whose monitor commands go through the cache.
type cachedDevice struct {
	model.Device
	cache              *monitorCache
	target, user, pass string
}

func (d *cachedDevice) Command(ctx context.Context, command string, args map[string]any) ([]model.Row, error) {
	if !strings.HasSuffix(command, "/monitor") || d.cache.ttl <= 0 {
		return d.Device.Command(ctx, command, args)
	}
	key := monitorKey(d.target, d.user, d.pass, command, args)
	return d.cache.do(ctx, key, func() ([]model.Row, error) { return d.Device.Command(ctx, command, args) })
}
