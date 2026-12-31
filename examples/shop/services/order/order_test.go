package order

import (
	"testing"
	"time"
)

func TestPay(t *testing.T) {
	now := time.Unix(0, 0)
	s := &Service{Stock: 1, Orders: map[string]*Order{}, Now: func() time.Time { return now }, Charge: func(string) error { return nil }}
	s.Reserve("a")
	if err := s.Pay("a"); err != nil || s.Orders["a"].Status != "paid" {
		t.Fatal(err, s.Orders["a"])
	}
}
