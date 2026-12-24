package service

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/go-redis/redis/v8"
	"github.com/stretchr/testify/assert"

	"github.com/c9s/bbgo/pkg/fixedpoint"
)

// requireRedis returns a client for the local Redis at 127.0.0.1:6379.
//
// The test skips when nothing answers there, so go test ./pkg/... passes on a
// machine without Redis. The CI workflow provisions one, so the test still runs
// there. Set TEST_REDIS to make an unreachable Redis a failure instead of a skip.
func requireRedis(t *testing.T) *redis.Client {
	t.Helper()

	client := redis.NewClient(&redis.Options{Addr: "127.0.0.1:6379", DB: 0})
	t.Cleanup(func() { _ = client.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	if err := client.Ping(ctx).Err(); err != nil {
		if _, required := os.LookupEnv("TEST_REDIS"); required {
			t.Fatalf("TEST_REDIS is set but redis is unreachable: %v", err)
		}
		t.Skipf("redis is unreachable at 127.0.0.1:6379, skipping: %v", err)
	}

	return client
}

func TestRedisPersistentService(t *testing.T) {
	redisService := NewRedisPersistenceService(&RedisPersistenceConfig{
		Redis: requireRedis(t),
	})
	assert.NotNil(t, redisService)

	store := redisService.NewStore("bbgo", "test")
	assert.NotNil(t, store)

	err := store.Reset()
	assert.NoError(t, err)

	var fp fixedpoint.Value
	err = store.Load(fp)
	assert.Error(t, err)
	assert.EqualError(t, ErrPersistenceNotExists, err.Error())

	fp = fixedpoint.NewFromFloat(3.1415)
	err = store.Save(&fp)
	assert.NoError(t, err, "should store value without error")

	var fp2 fixedpoint.Value
	err = store.Load(&fp2)
	assert.NoError(t, err, "should load value without error")
	assert.Equal(t, fp, fp2)

	err = store.Reset()
	assert.NoError(t, err)
}
