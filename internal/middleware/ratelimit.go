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

// RateLimitByIP enforces a lightweight per-IP fixed-window rate limit.
func RateLimitByIP(maxRequests int, window time.Duration) gin.HandlerFunc {
	var mu sync.Mutex
	buckets := make(map[string]*rateBucket)

	return func(c *gin.Context) {
		ip := c.ClientIP()
		now := time.Now()

		mu.Lock()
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
