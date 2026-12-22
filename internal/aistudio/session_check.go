package aistudio

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Mag1cFall/AIStudio2API/internal/camoufoxnative"
)

// CheckAccountSession checks the stored login without starting a worker, generating
// content, or recording a model request. A fresh login check can recover a
// previous auth failure, but cannot lift a restriction on model generation.
func (p *AccountPool) CheckAccountSession(ctx context.Context, accountID string) error {
	return p.checkAccountSession(ctx, accountID, nil)
}

// RefreshQuotaCatalog checks the login and refreshes the account's entitlements
// without starting a worker or performing a generation-based verification.
func (s *PooledService) RefreshQuotaCatalog(ctx context.Context, accountID string) error {
	return s.pool.checkAccountSession(ctx, accountID, s.client)
}

func (p *AccountPool) checkAccountSession(ctx context.Context, accountID string, client *Client) error {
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
	state := account.State
	if p.byID[account.ID] != account || !account.Config.Enabled ||
		(state != AccountReady && state != AccountAuthRequired && state != AccountRestricted) {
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

	var page *camoufoxnative.PageCatalog
	if !valid {
		err = camoufoxnative.ErrAuthenticationRequired
	} else if check == nil {
		return errors.New("AI Studio 会话检查不可用")
	} else {
		type probeResult struct {
			target *Account
			page   *camoufoxnative.PageCatalog
		}
		key := fmt.Sprintf("session:%p:%d:%s:%t", account, generation, state, client != nil)
		done := p.sessions.DoChan(key, func() (any, error) {
			result := probeResult{target: target}
			if client != nil {
				result.page = new(camoufoxnative.PageCatalog)
			}
			return result, check(ctx, target, result.page)
		})
		select {
		case <-ctx.Done():
			return ctx.Err()
		case result := <-done:
			// A concurrent check may have started before a proxy edit.
			probe := result.Val.(probeResult)
			probed := probe.target
			if probed.Config != target.Config || probed.PoolProxy("") != target.PoolProxy("") {
				return ErrNoEligibleAccount
			}
			err = result.Err
			page = probe.page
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
		account.Config != target.Config || account.PoolProxy("") != target.PoolProxy("") {
		p.mu.Unlock()
		return ErrNoEligibleAccount
	}
	if account.State != state || checkedAt.Before(account.authCheckedAt) {
		// A concurrent check may already have confirmed the same login.
		ready := account.State == AccountReady
		p.mu.Unlock()
		if err == nil && ready {
			return nil
		}
		return ErrNoEligibleAccount
	}
	if err == nil {
		account.authCheckedAt = checkedAt
		if state == AccountAuthRequired {
			account.State = initialAccountState(account.Config, account.StorageState, account.runtime)
			account.stateMessage = account.runtime.Restricted
			p.notifyLocked()
		}
	} else if DefinitiveAuthenticationFailure(err) {
		account.State = AccountAuthRequired
		account.stateMessage = camoufoxnative.ErrAuthenticationRequired.Error()
		account.authCheckedAt = checkedAt
		p.notifyLocked()
	}
	refresh := err == nil && page != nil && page.Logging != nil && !account.initializedAt.After(checkedAt)
	hidden := account.hiddenModels
	p.mu.Unlock()
	if denial := RestrictionDenial(err); denial != nil {
		return errors.Join(err, p.MarkRestricted(account.ID, denial))
	}
	if refresh {
		tier, catalog, catalogErr := decodePageCatalog(*page)
		if catalogErr != nil {
			// A partial directory response does not invalidate the login or
			// overwrite the last complete tier and model pair.
			p.recordCatalogFailure(account.ID, catalogErr)
			return nil
		}
		catalog = catalog.withHidden(hidden)
		if err := p.setCatalog(ctx, account.ID, tier, catalog.models, checkedAt); err != nil {
			return err
		}
		source := catalog.source
		catalog.source = nil
		client.installPageCatalog(account.ID, tier, catalog, *page)
		p.SetDefaultModel(account.ID, catalog.defaultModel)
		if err := p.SaveCatalogCache(account.ID, source); err != nil {
			return err
		}
	}
	return err
}
