package main

import "github.com/karma-git/appkit-go/appkit/redis"

func main() {
	if redis.NewClient(redis.Config{}).Raw() != nil {
		panic("expected nil Redis client before Start")
	}
}
