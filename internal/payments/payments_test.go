package payments

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/YashSejani/realtime-dispatch/internal/httpx/apierr"
	"github.com/YashSejani/realtime-dispatch/internal/store/db"
)

const testSecret = "whsec_unit_test"

func TestVerify(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	body := []byte(`{"id":"evt_1"}`)
	good := Sign(testSecret, now, body)
	_, goodV1, _ := strings.Cut(good, ",")

	cases := []struct {
		name, header string
		body         []byte
		want         error
	}{
		{"valid", good, body, nil},
		{"valid with spaces", strings.Replace(good, ",", ", ", 1), body, nil},
		{"valid among several v1", strings.Replace(good, ",", ",v1=abcd,", 1), body, nil},
		{"4 min 59 s old", Sign(testSecret, now.Add(-299*time.Second), body), body, nil},
		{"wrong secret", Sign("other", now, body), body, apierr.ErrInvalidSignature},
		{"changed body", good, []byte(`{"id":"evt_2"}`), apierr.ErrInvalidSignature},
		{"changed timestamp", "t=1800000001," + goodV1, body, apierr.ErrInvalidSignature},
		{"empty v1", "t=1800000000,v1=", body, apierr.ErrInvalidSignature},
		{"too old", Sign(testSecret, now.Add(-301*time.Second), body), body, apierr.ErrStaleSignature},
		{"from the future", Sign(testSecret, now.Add(301*time.Second), body), body, apierr.ErrStaleSignature},
		{"missing", "", body, apierr.ErrBadSignatureHeader},
		{"no timestamp", goodV1, body, apierr.ErrBadSignatureHeader},
		{"no v1", "t=1800000000", body, apierr.ErrBadSignatureHeader},
		{"timestamp not a number", "t=now," + goodV1, body, apierr.ErrBadSignatureHeader},
		{"v1 not hex", "t=1800000000,v1=zz", body, apierr.ErrBadSignatureHeader},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if err := verify(testSecret, c.header, c.body, now); !errors.Is(err, c.want) {
				t.Fatalf("got %v, want %v", err, c.want)
			}
		})
	}
}

// A value worked out separately, so a mistake shared by Sign and verify can't hide:
//
//	printf '1800000000.{"id":"evt_1"}' | openssl dgst -sha256 -hmac whsec_unit_test
func TestSignatureMatchesOpenSSL(t *testing.T) {
	got := Sign(testSecret, time.Unix(1_800_000_000, 0), []byte(`{"id":"evt_1"}`))
	if want := "t=1800000000,v1=246ffe339a7a6fd7b3fe21ba1d748cac915ffd97f87b27f18c9058b5655a3d1a"; got != want {
		t.Fatalf("got %s", got)
	}
}

func TestDecide(t *testing.T) {
	order := func(status, payment string) db.Order {
		return db.Order{Status: status, PaymentStatus: payment, TotalPaise: 28000}
	}
	cases := []struct {
		name  string
		order db.Order
		paise int64
		want  string
	}{
		{"pays the order", order("PLACED", "PENDING"), 28000, applied},
		{"wrong amount", order("PLACED", "PENDING"), 27999, amountMismatch},
		{"already paid", order("ACCEPTED", "PAID"), 28000, ignored},
		{"cancelled first", order("CANCELLED", "PENDING"), 28000, orderCancelled},
		{"already refunding", order("CANCELLED", "REFUND_PENDING"), 28000, ignored},
	}
	for _, c := range cases {
		if got := decide(c.order, c.paise); got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}
}
