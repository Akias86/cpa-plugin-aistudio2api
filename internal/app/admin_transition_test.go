package app

import (
	"context"
	"testing"
	"testing/synctest"

	"github.com/Mag1cFall/AIStudio2API/internal/aistudio"
	"github.com/Mag1cFall/AIStudio2API/internal/config"
)

func TestPluginCloseWaitsForAccountTransition(t *testing.T) {
	cfg := config.Default()
	cfg.AuthStates = t.TempDir()
	cfg.Proxy = "http://127.0.0.1:1"
	synctest.Test(t, func(t *testing.T) {
		rt, err := NewPluginRuntime(t.Context(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		admin := rt.Manager.current.admin.(*runtimeAdmin)
		const id = "sync@example.com"
		cancelled, release := make(chan struct{}), make(chan struct{})
		admin.startTransition(id, aistudio.AccountSyncing, func(ctx context.Context) {
			<-ctx.Done()
			close(cancelled)
			<-release // 模拟收到取消信号后仍在收尾的目录同步
		})
		done := admin.transitions[id].done
		closed := make(chan error, 1)
		go func() { closed <- rt.Close() }()
		<-cancelled
		synctest.Wait()
		if len(closed) != 0 {
			t.Error("Close returned while account synchronization was still running")
		}
		admin.startTransition("late@example.com", aistudio.AccountSyncing, func(context.Context) {
			t.Error("started a new account sync during shutdown")
		})
		close(release)
		if err := <-closed; err != nil {
			t.Fatal(err)
		}
		select {
		case <-done:
		default:
			t.Error("Close returned before the final account snapshot finished")
		}
	})
}
