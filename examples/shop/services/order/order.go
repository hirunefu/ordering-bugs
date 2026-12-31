// Package order sells one seat.
package order

import "time"

// Order is one customer's order.
type Order struct {
	Status   string // reserved, paid or cancelled
	Deadline time.Time
}

// Service keeps the orders of one seat.
type Service struct {
	Now    func() time.Time
	Charge func(orderID string) error
	Orders map[string]*Order
	Stock  int
}

// Reserve holds the seat for thirty minutes.
func (s *Service) Reserve(id string) {
	if s.Stock == 0 || s.Orders[id] != nil {
		return
	}
	s.Stock--
	s.Orders[id] = &Order{Status: "reserved", Deadline: s.Now().Add(30 * time.Minute)}
}

// Pay charges the customer and confirms the order. The caller retries after an error.
func (s *Service) Pay(id string) error {
	o := s.Orders[id]
	if o == nil || o.Status != "reserved" && o.Status != "paying" {
		return nil
	}
	if err := s.Charge(id); err != nil {
		return err
	}
	o.Status = "paid"
	return nil
}

// Cancel gives the seat back.
func (s *Service) Cancel(id string) {
	if o := s.Orders[id]; o != nil && o.Status == "reserved" {
		o.Status = "cancelled"
		s.Stock++
	}
}

// Expire cancels the reservations that are over.
func (s *Service) Expire() {
	for _, o := range s.Orders {
		if o.Status != "paid" && s.Now().After(o.Deadline) {
			o.Status = "cancelled"
			s.Stock++
		}
	}
}
