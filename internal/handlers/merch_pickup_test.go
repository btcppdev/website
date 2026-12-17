package handlers

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"btcpp-web/external/getters"
	"btcpp-web/internal/config"
	"btcpp-web/internal/types"

	"github.com/google/uuid"
	"github.com/stripe/stripe-go/v86"
)

func TestOrganizationShopPickupForm(t *testing.T) {
	r := httptest.NewRequest("POST", "/", nil)
	r.PostForm = url.Values{
		"delivery_options":          {"1"},
		"event_ids":                 {"walkup", "both"},
		"pickup_event_ids":          {"preorder", "both"},
		"pickup_limit_preorder":     {"15"},
		"pickup_lead_days_preorder": {"14"},
	}
	events, err := organizationProductEventsFromForm(r)
	if err != nil || len(events) != 3 ||
		events["walkup"] != (types.MerchProductEvent{POS: true}) ||
		events["preorder"] != (types.MerchProductEvent{Pickup: true, Limit: 15, LeadDays: 14}) ||
		events["both"] != (types.MerchProductEvent{Pickup: true, POS: true}) {
		t.Fatalf("sales channels = %+v, %v", events, err)
	}
	r.PostForm.Set("pickup_limit_preorder", "-1")
	if _, err := organizationProductEventsFromForm(r); err == nil {
		t.Fatal("negative pickup limit accepted")
	}
}

func TestShopPickupOptions(t *testing.T) {
	now := time.Now()
	event := func(id string, days int) *types.Conf {
		return &types.Conf{Ref: id, Desc: id, PublicationStatus: "published", StartDate: now.AddDate(0, 0, days), EndDate: now.AddDate(0, 0, days+1), PickupAddressLine1: "Hall", PickupAddressCity: "City", PickupAddressCountry: "DE", Tickets: types.ConfTickets{{SalesEndAt: now.AddDate(0, 0, days)}}}
	}
	a, b, c := event("first", 2), event("second", 3), event("third", 4)
	p := &types.MerchProduct{ID: "one", OnlineEnabled: true, FulfillmentOrganizationID: "org", AllowEventPickup: true, Events: map[string]types.MerchProductEvent{
		a.Ref: {POS: true}, b.Ref: {Pickup: true, Limit: 3, Reserved: 1}, c.Ref: {Pickup: true},
	}}
	q := &types.MerchProduct{ID: "two", RequiresShipping: true, AllowEventPickup: true}
	cart := []*shopCartItem{{Product: p, Qty: 1}, {Product: p, Qty: 1}, {Product: q, Qty: 1}}
	options := func() shopDeliveryOptions { return shopDeliveryOptionsAt(cart, []*types.Conf{c, b, a}, now) }
	o := options()
	if !o.PickupOnly || len(o.PickupConfs) != 2 || o.PickupConfs[0] != b {
		t.Fatalf("unexpected options %+v", o)
	}
	if got, e := o.resolve(types.ShopFulfillmentEventPickup, c.Ref); e != nil || got != c {
		t.Fatal("later event unavailable", e)
	}
	if _, e := o.resolve(types.ShopFulfillmentShip, ""); e == nil {
		t.Fatal("shipping allowed")
	}
	cart[1].Qty++
	if len(options().PickupConfs) != 1 || options().PickupConfs[0] != c {
		t.Fatal("limit ignored across variants")
	}
	p.Events[c.Ref] = types.MerchProductEvent{Pickup: true, Cutoff: &now}
	if !options().Unavailable() {
		t.Fatal("cutoff ignored")
	}
	cart[1].Qty--
	b.PickupAddressCity = ""
	if !options().Unavailable() {
		t.Fatal("missing tax address")
	}
	b.PickupAddressCity = "City"
	q.AllowEventPickup = false
	if !options().Unavailable() {
		t.Fatal("no shared delivery method")
	}
	p.RequiresShipping = true
	if options().Unavailable() || options().PickupOnly || len(options().PickupConfs) != 0 {
		t.Fatal("shipping-only cart")
	}
}

// Exercise the real catalog, cart, quote and checkout handlers. Only the
// payment provider and the exchange rate are replaced.
func TestShopPickupCheckout(t *testing.T) {
	app := wizardTestApp(t)
	c := context.Background()
	org, conf := uuid.NewString(), uuid.NewString()
	email := org + "@example.test"
	exec := func(query string, args ...any) {
		t.Helper()
		if _, e := app.DB.Exec(c, query, args...); e != nil {
			t.Fatal(e)
		}
	}
	t.Cleanup(func() {
		app.DB.Exec(c, "DELETE FROM shop_orders WHERE buyer_email=$1", email)
		app.DB.Exec(c, "DELETE FROM merch_products WHERE fulfillment_organization_id=$1", org)
		app.DB.Exec(c, "DELETE FROM organization_shop_profiles WHERE organization_id=$1", org)
		app.DB.Exec(c, "DELETE FROM organizations WHERE id=$1", org)
		app.DB.Exec(c, "DELETE FROM conferences WHERE id=$1", conf)
	})
	exec(`INSERT INTO organizations(id,name) VALUES($1,$2)`, org, "Pickup "+org)
	exec(`INSERT INTO conferences(id,tag,description,date_desc,location,venue,timezone,publication_status,start_date,end_date,pickup_address_line1,pickup_address_city,pickup_address_country,pickup_address_postal_code)
 VALUES($1,$2,'Pickup test','June','Berlin','Test hall','UTC','published',now()+interval '30 days',now()+interval '31 days','Test hall','Berlin','DE','10115')`, conf, "pickup-"+org)
	exec(`INSERT INTO conference_tickets(conference_id,ticket_key,tier,sales_end_at) VALUES($1,'test','test',now()+interval '30 days')`, conf)
	profile := types.OrganizationShopProfile{BillingName: "Example", Billing: types.ShopAddress{Line1: "Test", City: "Berlin", PostalCode: "10115", Country: "DE"}}
	if _, e := getters.SaveOrganizationShopProfile(app, org, "", profile); e != nil {
		t.Fatal(e)
	}
	in := getters.OrganizationProductInput{MerchProductInput: getters.MerchProductInput{Slug: "pickup-" + org, Name: "Test wallet", ProductType: "accessories", Status: "published", BasePriceCents: 3500, StripeTaxCode: types.StripeTaxCodeTangibleGood}, OnlineEnabled: true, PickupOnly: true}
	if _, e := getters.SaveOrganizationProduct(app, org, in); e == nil {
		t.Fatal("published without pickup event")
	}
	in.Events = map[string]types.MerchProductEvent{conf: {Pickup: true, Limit: 1, LeadDays: 14}}
	product, e := getters.SaveOrganizationProduct(app, org, in)
	if e != nil {
		t.Fatal(e)
	}
	variant, e := getters.SaveOrganizationVariant(app, org, product, "", email, uuid.NewString(), getters.MerchVariantInput{SKU: org, Label: "Default", Status: "active"}, 3)
	if e != nil {
		t.Fatal(e)
	}
	if e = getters.POSConfigure(app, conf, variant, email, uuid.NewString(), true, 100, 1); e == nil {
		t.Fatal("pickup-only item transferred to register")
	}
	input := getters.ShopOrderInput{BuyerEmail: email, PaymentProvider: "card", SubtotalCents: 3500, TotalCents: 3500}
	item := getters.ShopOrderItemInput{
		ProductID: product, ProductTagSnapshot: "org-" + product, ProductNameSnapshot: in.Name,
		VariantID: variant, VariantLabelSnapshot: "Default", SKUSnapshot: org,
		Quantity: 1, UnitPriceCents: 3500, LineTotalCents: 3500,
		FulfillmentMethod: types.ShopFulfillmentEventPickup, PickupConferenceID: conf,
	}
	var start time.Time
	if err := app.DB.QueryRow(c, "SELECT start_date FROM conferences WHERE id=$1", conf).Scan(&start); err != nil {
		t.Fatal(err)
	}
	saved, err := getters.GetMerchProductByID(app, product)
	if err != nil {
		t.Fatal(err)
	}
	event := saved.Events[conf]
	cutoff := start.Add(-14 * 24 * time.Hour)
	if !event.CanPickUp(1, cutoff.Add(-time.Second)) || event.CanPickUp(1, cutoff) {
		t.Fatalf("expected pickup to close at %v, got %v", cutoff, event.Cutoff)
	}
	exec("UPDATE conferences SET start_date=now()+interval '13 days' WHERE id=$1", conf)
	if _, e = getters.CreateShopOrder(app, input, []getters.ShopOrderItemInput{item}); !errors.Is(e, getters.ErrPickupUnavailable) {
		t.Fatal("order after cutoff", e)
	}
	exec("UPDATE conferences SET start_date=$2 WHERE id=$1", conf, start)
	t.Run("one remaining slot across variants", func(t *testing.T) {
		second, err := getters.SaveOrganizationVariant(app, org, product, "", email, uuid.NewString(), getters.MerchVariantInput{SKU: org + "-2", Label: "Second", Status: "active"}, 3)
		if err != nil {
			t.Fatal(err)
		}
		type result struct {
			order *types.ShopOrder
			err   error
		}
		results := make(chan result, 2)
		for _, id := range []string{variant, second} {
			go func(id string) {
				line := item
				line.VariantID = id
				o, err := getters.CreateShopOrder(app, input, []getters.ShopOrderItemInput{line})
				results <- result{o, err}
			}(id)
		}
		first, secondResult := <-results, <-results
		if first.err != nil {
			first, secondResult = secondResult, first
		}
		if first.err != nil || !errors.Is(secondResult.err, getters.ErrPickupUnavailable) {
			t.Fatalf("expected one reservation, got errors %v and %v", first.err, secondResult.err)
		}
		// Cancellation must free the slot for the checkout below.
		if err := getters.CancelShopOrder(app, first.order.ID, email, "changed plans"); err != nil {
			t.Fatal(err)
		}
	})
	prev := shopRate
	shopRate = &merchExchangeRate{fetch: func(string) (float64, error) { return 90000, nil }}
	defer func() { shopRate = prev }()
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/tax/calculations":
			if r.FormValue("customer_details[address][city]") != "Berlin" || r.FormValue("ship_from_details[address][city]") != "Berlin" {
				t.Errorf("wrong pickup tax address %v", r.Form)
			}
			fmt.Fprintf(w, `{"id":"taxcalc_%s","object":"tax.calculation","tax_amount_exclusive":100,"expires_at":2000000000}`, uuid.NewString())
		case "/v1/checkout/sessions":
			fmt.Fprint(w, `{"id":"cs_pickup","object":"checkout.session","url":"https://example.test/pay"}`)
		default:
			t.Errorf("unexpected provider request %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer provider.Close()
	previous := stripe.GetBackend(stripe.APIBackend)
	defer stripe.SetBackend(stripe.APIBackend, previous)
	stripe.SetBackend(stripe.APIBackend, stripe.GetBackendWithConfig(stripe.APIBackend, &stripe.BackendConfig{URL: stripe.String(provider.URL), HTTPClient: provider.Client()}))
	request := func(handler func(http.ResponseWriter, *http.Request, *config.AppContext), form url.Values) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/shop/checkout", strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		app.Session.LoadAndSave(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			saveShopCart(app, r, []shopCartLine{{VariantID: variant, Qty: 1}})
			handler(w, r, app)
		})).ServeHTTP(w, r)
		return w
	}
	w := request(ShopCheckout, nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), conf) || strings.Contains(w.Body.String(), `value="ship"`) || strings.Contains(w.Body.String(), `name="address1"`) {
		t.Fatalf("pickup checkout %d %s", w.Code, w.Header().Get("Location"))
	}
	form := url.Values{"email": {email}, "name": {"Buyer"}, "payment_method": {"card"}, "fulfillment": {"ship"}}
	if w := request(ShopShippingRates, form); w.Code != 422 {
		t.Fatal("shipping offered", w.Code)
	}
	if w := request(ShopCheckoutCreate, form); !strings.Contains(w.Body.String(), "requires event pickup") {
		t.Fatal("shipping accepted", w.Code)
	}
	form.Set("fulfillment", "pickup")
	form.Set("pickup_conf_id", uuid.NewString())
	if w := request(ShopTaxQuote, form); w.Code != 422 {
		t.Fatal("unavailable event accepted", w.Code)
	}
	form.Set("pickup_conf_id", conf)
	if w := request(ShopTaxQuote, form); w.Code != 200 || !strings.Contains(w.Body.String(), `"total_cents":3600`) {
		t.Fatalf("tax %d %s", w.Code, w.Body.String())
	}
	if w := request(ShopCheckoutCreate, form); w.Code != 303 || w.Header().Get("Location") != "https://example.test/pay" {
		t.Fatal("payment handoff failed", w.Code, w.Header().Get("Location"))
	}
	order, e := getters.GetLatestPendingShopOrderByEmail(app, email)
	if e != nil || order == nil {
		t.Fatal("no pending order", e)
	}
	order, e = getters.GetShopOrderByID(app, order.ID)
	if e != nil || len(order.Items) != 1 || order.Items[0].PickupConferenceID != conf || order.ShippingAmountCents != 0 || order.TotalCents != 3600 {
		t.Fatal("pickup order", order, e)
	}
	line := order.Items[0]
	var receipt bytes.Buffer
	if e = app.TemplateCache.ExecuteTemplate(&receipt, "shop/receipt.tmpl", &DashboardPage{ShopOrder: order}); e != nil || !strings.Contains(receipt.String(), "Pickup test") {
		t.Fatal("receipt missing event", e)
	}
	if e = getters.MarkShopOrderItemPickedUp(app, line.ID, "", conf, email, "test"); e == nil {
		t.Fatal("unpaid handover")
	}
	if _, e = getters.CreateShopOrder(app, input, []getters.ShopOrderItemInput{item}); !errors.Is(e, getters.ErrPickupUnavailable) {
		t.Fatal("double booking", e)
	}
	if _, e = getters.MarkShopOrderPaid(app, order.ID, "stripe", "cs_"+org, 100, 3600); e != nil {
		t.Fatal(e)
	}
	var noticeID string
	if err := app.DB.QueryRow(c, "SELECT id::text FROM organization_sale_notifications WHERE order_id=$1 AND organization_id=$2", order.ID, org).Scan(&noticeID); err != nil {
		t.Fatal(err)
	}
	notice, e := getters.GetOrganizationSaleNotice(app, noticeID)
	if e != nil || notice.Event != "Pickup test · June" {
		t.Fatal("pickup event missing from supplier notification", notice, e)
	}
	sales, e := getters.ListOrganizationShopOrders(app, org)
	if e != nil || len(sales) != 1 || sales[0].CanShip || len(sales[0].Items) != 1 || sales[0].Items[0].PickupEvent != notice.Event {
		t.Fatal("supplier pickup order", sales, e)
	}
	pickups, e := getters.ListShopPickupsForConference(app, conf)
	if e != nil || len(pickups) != 1 || pickups[0].PublicID != order.PublicID {
		t.Fatal("desk list", pickups, e)
	}
	if e = getters.MarkShopOrderItemPickedUp(app, line.ID, "", uuid.NewString(), email, "test"); e == nil {
		t.Fatal("wrong event handover")
	}
	if e = getters.MarkShopOrderItemPickedUp(app, line.ID, "", conf, email, "test"); e != nil {
		t.Fatal(e)
	}
	if e = getters.MarkShopOrderItemPickedUp(app, line.ID, order.ID, "", email, "test"); e == nil {
		t.Fatal("duplicate pickup")
	}
	v, p, e := getters.GetMerchVariant(app, variant)
	if e != nil || v.Stock != 2 || p.Events[conf].Reserved != 1 {
		t.Fatal("stock after collection", v, p, e)
	}
}
