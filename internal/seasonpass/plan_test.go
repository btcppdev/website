package seasonpass

import "testing"

func TestPlanPricesAndBenefits(t *testing.T) {
	for _, c := range []struct {
		from, to, payment string
		want              int64
	}{{"", "seasonal", "opennode", 119900}, {"", "all-season", "opennode", 179900}, {"", "patron", "opennode", 349900}, {"", "seasonal", "stripe", 125895}, {"seasonal", "all-season", "opennode", 60000}, {"all-season", "patron", "stripe", 178500}} {
		got, e := Price(c.from, c.to, c.payment)
		if e != nil || got != c.want {
			t.Fatalf("%+v: got %d %v", c, got, e)
		}
	}
	for _, c := range [][3]string{{"patron", "seasonal", "stripe"}, {"seasonal", "seasonal", "opennode"}, {"", "cheap", "stripe"}, {"", "patron", "cash"}} {
		if _, e := Price(c[0], c[1], c[2]); e == nil {
			t.Fatal("invalid plan accepted", c)
		}
	}
	p, _ := Lookup("seasonal")
	if p.Tickets != 3 || p.Merch || p.FriendTickets != 0 || p.Recognition {
		t.Fatal("seasonal benefits", p)
	}
	p, _ = Lookup("all-season")
	if p.Tickets != 5 || p.FriendTickets != 5 || !p.Recognition || !p.EarlyRecordings || p.GuestTickets != 0 {
		t.Fatal("all-season benefits", p)
	}
	p, _ = Lookup("patron")
	if p.FriendTickets != 8 || p.GuestTickets != 5 || !p.Challenge || !p.VIP {
		t.Fatal("patron benefits", p)
	}
}

func TestCatalogUpgradePreservesContract(t *testing.T) {
	old, _ := Lookup("seasonal")
	next, _ := Lookup("all-season")
	old.PriceCents = 99900
	next.PriceCents = 189900
	if amount, e := UpgradePrice(&old, next, "opennode"); e != nil || amount != 90000 {
		t.Fatal(amount, e)
	}
	next.Canvas = false
	if _, e := UpgradePrice(&old, next, "stripe"); e == nil {
		t.Fatal("upgrade removed existing benefit")
	}
	c := DefaultCatalog()
	if c.HasSales() {
		t.Fatal("migration defaults should be paused")
	}
	c.Paused = false
	c.Offers[0].Visible = false
	if _, e := c.Available("seasonal"); e == nil {
		t.Fatal("hidden tier available")
	}
	if _, e := c.Available("all-season"); e != nil {
		t.Fatal(e)
	}
}
