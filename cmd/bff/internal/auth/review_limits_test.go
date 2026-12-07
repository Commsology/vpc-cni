package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	authnv1 "k8s.io/api/authentication/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

// reviewerWithClock builds a reviewer whose clock the test moves, and counts the
// TokenReview calls that reach the API server. Tokens named "good" authenticate.
func reviewerWithClock(t *testing.T) (*tokenReviewer, *time.Time, *int) {
	t.Helper()
	cs := fake.NewSimpleClientset()
	calls := 0
	cs.PrependReactor("create", "tokenreviews", func(a k8stesting.Action) (bool, runtime.Object, error) {
		calls++
		tr := a.(k8stesting.CreateAction).GetObject().(*authnv1.TokenReview)
		if tr.Spec.Token == "good" {
			return true, &authnv1.TokenReview{Status: authnv1.TokenReviewStatus{Authenticated: true, User: authnv1.UserInfo{Username: "alice"}}}, nil
		}
		return true, &authnv1.TokenReview{}, nil
	})
	now := time.Unix(1_000_000, 0)
	tr := NewTokenReviewer(cs, time.Minute).(*tokenReviewer)
	tr.now = func() time.Time { return now }
	return tr, &now, &calls
}

func TestTokenReviewer_RejectedTokenIsRememberedBriefly(t *testing.T) {
	tr, now, calls := reviewerWithClock(t)
	for i := 0; i < 5; i++ {
		if u, err := tr.Review(context.Background(), "bad"); u != nil || err != nil {
			t.Fatalf("review %d: %+v, %v", i, u, err)
		}
	}
	if *calls != 1 {
		t.Fatalf("got %d TokenReviews for one repeated bad token, want 1", *calls)
	}
	*now = now.Add(rejectedTTL + time.Second)
	if _, err := tr.Review(context.Background(), "bad"); err != nil {
		t.Fatal(err)
	}
	if *calls != 2 {
		t.Fatalf("got %d TokenReviews after the memory expired, want 2", *calls)
	}
}

func TestTokenReviewer_ManyDifferentBadTokensAreLimited(t *testing.T) {
	tr, now, calls := reviewerWithClock(t)
	var limited int
	for i := 0; i < reviewBurst+50; i++ {
		_, err := tr.Review(context.Background(), fmt.Sprintf("bad-%d", i))
		if errors.Is(err, ErrTooManyReviews) {
			limited++
		} else if err != nil {
			t.Fatal(err)
		}
	}
	if *calls != reviewBurst {
		t.Fatalf("got %d TokenReviews in one instant, want the burst of %d", *calls, reviewBurst)
	}
	if limited != 50 {
		t.Fatalf("got %d limited calls, want 50", limited)
	}
	*now = now.Add(2 * time.Second)
	if _, err := tr.Review(context.Background(), "bad-fresh"); err != nil {
		t.Fatalf("review after the bucket refilled: %v", err)
	}
}

func TestTokenReviewer_CachedUsersAreNotLimited(t *testing.T) {
	tr, _, calls := reviewerWithClock(t)
	if u, err := tr.Review(context.Background(), "good"); u == nil || err != nil {
		t.Fatalf("first review: %+v, %v", u, err)
	}
	for i := 0; i < reviewBurst+50; i++ {
		_, _ = tr.Review(context.Background(), fmt.Sprintf("bad-%d", i))
	}
	for i := 0; i < 100; i++ {
		if u, err := tr.Review(context.Background(), "good"); u == nil || err != nil {
			t.Fatalf("cached user refused during an attack: %+v, %v", u, err)
		}
	}
	if *calls != reviewBurst {
		t.Fatalf("got %d TokenReviews, want the burst of %d (the good token took one)", *calls, reviewBurst)
	}
}

func TestGate_TooManyReviewsIs429(t *testing.T) {
	h, _ := gateFixture(fakeReviewer{err: ErrTooManyReviews}, fakeAuthorizer{})
	rec := serveRec(h, http.MethodGet, "/api/v1/x", map[string]string{"Authorization": "Bearer t"})
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429", rec.Code)
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Error("no Retry-After header")
	}
}
