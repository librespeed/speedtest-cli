package defs

import "context"

type fallbackKey struct{}

// WithFallback has f called when a request made with ctx fails over HTTP/3 or
// finds its connection silent, and its server is moved to TCP. f can be called
// from another goroutine and more than once.
func WithFallback(ctx context.Context, f func()) context.Context {
	return context.WithValue(ctx, fallbackKey{}, f)
}

// FellBack calls the function set by WithFallback, if any.
func FellBack(ctx context.Context) {
	if f, ok := ctx.Value(fallbackKey{}).(func()); ok {
		f()
	}
}
