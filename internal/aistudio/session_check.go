package aistudio

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Mag1cFall/AIStudio2API/internal/camoufoxnative"
)

// CheckAccountSession checks the stored login without starting a worker, generating
// content, or recording a model request. Only a definite denial changes pool state.
func (p *AccountPool) CheckAccountSession(ctx context.Context, accountID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	account, err := p.Account(accountID)
	if err != nil {
		return err
	}
	if _, err := p.cachedStorageState(account); err != nil {
		return err
	}
	p.mu.Lock()
	if p.byID[account.ID] != account || !account.Config.Enabled || account.State != AccountReady {
		p.mu.Unlock()
		return ErrNoEligibleAccount
	}
	// The checker reads the account's storage path and routing settings. Snapshot
	// them under the lock, then release it for the entire network round trip.
	target := &Account{ID: account.ID, Config: account.Config, StoragePath: account.StoragePath}
	target.SetPoolProxy(account.PoolProxy(""))
	check, generation := p.sessionCheck, account.authGeneration
	checkedAt := time.Now()
	valid := account.StorageState.HasValidSigningCookies(checkedAt)
	p.mu.Unlock()

	if !valid {
		err = camoufoxnative.ErrAuthenticationRequired
	} else if check == nil {
		return errors.New("AI Studio 会话检查不可用")
	} else {
		key := fmt.Sprintf("session:%p:%d", account, generation)
		done := p.sessions.DoChan(key, func() (any, error) {
			return target, check(ctx, target)
		})
		select {
		case <-ctx.Done():
			return ctx.Err()
		case result := <-done:
			// A concurrent check may have started before a proxy edit.
			probed := result.Val.(*Account)
			if probed.Config != target.Config || probed.PoolProxy("") != target.PoolProxy("") {
				return ErrNoEligibleAccount
			}
			err = result.Err
		}
	}

	// A login, renewal or settings change can finish while the check is in flight.
	// Never apply the previous session's result to its replacement.
	account.storageMu.Lock()
	defer account.storageMu.Unlock()
	p.mu.Lock()
	if err == nil && !account.StorageState.HasValidSigningCookies(time.Now()) {
		err = camoufoxnative.ErrAuthenticationRequired
	}
	if p.byID[account.ID] != account || account.authGeneration != generation ||
		account.Config != target.Config || account.PoolProxy("") != target.PoolProxy("") ||
		account.State != AccountReady || (err != nil && checkedAt.Before(account.authCheckedAt)) {
		p.mu.Unlock()
		return ErrNoEligibleAccount
	}
	if err == nil && checkedAt.After(account.authCheckedAt) {
		account.authCheckedAt = checkedAt
	}
	if DefinitiveAuthenticationFailure(err) {
		account.State = AccountAuthRequired
		account.stateMessage = camoufoxnative.ErrAuthenticationRequired.Error()
		account.authCheckedAt = checkedAt
		p.notifyLocked()
	}
	p.mu.Unlock()
	if denial := RestrictionDenial(err); denial != nil {
		return errors.Join(err, p.MarkRestricted(account.ID, denial))
	}
	return err
}
