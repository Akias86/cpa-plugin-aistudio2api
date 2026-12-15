package camoufoxnative

import (
	"context"
	"io"
	"net/http"
)

// ProtectedResponse 表示由固定指纹运行时流式返回的 MakerSuite 响应
type ProtectedResponse struct {
	StatusCode int
	Header     http.Header
	Body       io.ReadCloser
	Proof      string
}

type protectedSentKey struct{}

// WithProtectedSent 注册受保护请求实际发出到上游时的回调
func WithProtectedSent(ctx context.Context, onSent func()) context.Context {
	if onSent == nil {
		return ctx
	}
	return context.WithValue(ctx, protectedSentKey{}, onSent)
}

// ProtectedSent 返回上下文中注册的受保护请求发出回调，没有时返回 nil
func ProtectedSent(ctx context.Context) func() {
	onSent, _ := ctx.Value(protectedSentKey{}).(func())
	return onSent
}
