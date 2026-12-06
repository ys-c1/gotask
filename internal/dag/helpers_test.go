package dag_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// 测试辅助：一个永不响应的服务端，用于验证取消能否打断在途 http 调用。
func newHangingServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done() // 挂住直到客户端断开
	}))
	return srv
}

func httpRequest(ctx context.Context, url string) (*http.Request, error) {
	return http.NewRequestWithContext(ctx, http.MethodPost, url, nil)
}

func doRequest(req *http.Request) (*http.Response, error) {
	return http.DefaultClient.Do(req)
}
