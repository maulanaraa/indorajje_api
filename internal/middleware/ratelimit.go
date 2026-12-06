package middleware

import (
	"net/http"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

type rateBucket struct {
	count     int
	resetTime time.Time
}

// RateLimitByIP enforces a lightweight per-IP fixed-window rate limit with lazy eviction.
func RateLimitByIP(maxRequests int, window time.Duration) gin.HandlerFunc {
	var mu sync.Mutex
	buckets := make(map[string]*rateBucket)
	nextCleanup := time.Now().Add(window)

	return func(c *gin.Context) {
		ip := c.ClientIP()
		now := time.Now()

		mu.Lock()
		if now.After(nextCleanup) || len(buckets) > 4096 {
			for k, v := range buckets {
				if now.After(v.resetTime) {
					delete(buckets, k)
				}
			}
			nextCleanup = now.Add(window)
		}

		b, exists := buckets[ip]
		if !exists || now.After(b.resetTime) {
			b = &rateBucket{count: 0, resetTime: now.Add(window)}
			buckets[ip] = b
		}
		b.count++
		current := b.count
		mu.Unlock()

		if current > maxRequests {
			c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{
				"error": "too many requests, please try again shortly",
			})
			return
		}
		c.Next()
	}
}
