package server

import "testing"

// A console may connect while the gateway is stopping. It has to end as well.
func TestConsoleThatComesTooLate(t *testing.T) {
	n := newNews()
	n.close()
	items, stop := n.listen()
	defer stop()
	select {
	case _, open := <-items:
		if open {
			t.Fatal("got news")
		}
	default:
		t.Fatal("this console would keep the gateway from stopping")
	}
}
