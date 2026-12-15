package security

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPINVerifyAndLockout(t *testing.T) {
	pm := NewPINManager("123456")
	if !pm.Required() || pm.Length() != 6 {
		t.Fatalf("unexpected PIN metadata: req=%v len=%d", pm.Required(), pm.Length())
	}

	// 4 failures -> not locked yet
	for i := 0; i < MaxPINAttempts-1; i++ {
		ok, locked, _ := pm.Verify("1.2.3.4", "000000")
		if ok || locked {
			t.Fatalf("attempt %d: got ok=%v locked=%v", i+1, ok, locked)
		}
	}
	// 5th failure -> locked
	ok, locked, _ := pm.Verify("1.2.3.4", "000000")
	if ok || !locked {
		t.Fatalf("5th attempt should lock: ok=%v locked=%v", ok, locked)
	}
	// Correct PIN still locked for same IP
	ok, locked, _ = pm.Verify("1.2.3.4", "123456")
	if ok || !locked {
		t.Fatalf("locked IP should stay locked")
	}
	// Different IP succeeds
	ok, locked, _ = pm.Verify("5.6.7.8", "123456")
	if !ok || locked {
		t.Fatalf("other IP should succeed")
	}

	// Cookie auth
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	if pm.IsAuthenticated(req) {
		t.Fatal("unauthenticated request should fail")
	}
	req.AddCookie(&http.Cookie{Name: CookieName, Value: pm.CookieToken()})
	if !pm.IsAuthenticated(req) {
		t.Fatal("valid HMAC cookie should authenticate")
	}
}
