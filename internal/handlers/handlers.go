package handlers

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/ioutil"
	"math"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"btcpp-web/external/coingecko"
	"btcpp-web/external/getters"
	"btcpp-web/external/spaces"
	"btcpp-web/internal/api"
	"btcpp-web/internal/artwork"
	"btcpp-web/internal/auth"
	"btcpp-web/internal/config"
	"btcpp-web/internal/emails"
	"btcpp-web/internal/helpers"
	"btcpp-web/internal/i18n"
	"btcpp-web/internal/ics"
	"btcpp-web/internal/imgproc"
	"btcpp-web/internal/missives"
	appmetrics "btcpp-web/internal/observability"
	"btcpp-web/internal/publicid"
	"btcpp-web/internal/requestid"
	"btcpp-web/internal/types"
	"btcpp-web/internal/volunteers"

	"github.com/gorilla/mux"
	"github.com/gorilla/schema"

	stripe "github.com/stripe/stripe-go/v86"
	"github.com/stripe/stripe-go/v86/checkout/session"
	stripeInvoice "github.com/stripe/stripe-go/v86/invoice"
	"github.com/stripe/stripe-go/v86/webhook"
)

var pages []string = []string{"index", "vegas25", "terms", "privacy"}

const (
	maxFormBodyBytes         = 1 << 20  // 1 MiB
	maxMultipartBodyBytes    = 12 << 20 // 12 MiB
	maxUploadFileBytes       = 10 << 20 // 10 MiB
	maxPresentationBytes     = 40 << 20 // 40 MiB
	maxPresentationBodyBytes = 42 << 20 // 42 MiB
	maxWebhookBodyBytes      = 1 << 20  // 1 MiB
)

var errUploadTooLarge = errors.New("uploaded file is too large")

var whoIsCache = struct {
	sync.Mutex
	app       *config.AppContext
	people    []*WhoIsPerson
	publicIDs map[string]string
	expires   time.Time
}{}

func limitRequestBody(w http.ResponseWriter, r *http.Request, max int64) {
	r.Body = http.MaxBytesReader(w, r.Body, max)
}

func fieldGroup(name string, v interface{}, isRange bool) EmailFieldGroup {
	fields := getStructFields(v)
	prefix := name + "."
	if isRange {
		prefix = "."
	}
	items := make([]string, len(fields))
	for i, f := range fields {
		items[i] = prefix + f
	}
	return EmailFieldGroup{Name: name, Items: items, IsRange: isRange}
}

func getStructFields(v interface{}) []string {
	t := reflect.TypeOf(v)
	if t.Kind() == reflect.Ptr {
		t = t.Elem()
	}
	var fields []string
	for i := 0; i < t.NumField(); i++ {
		fields = append(fields, t.Field(i).Name)
	}
	return fields
}

func newFormDecoder() *schema.Decoder {
	dec := schema.NewDecoder()
	dec.IgnoreUnknownKeys(true)
	dec.RegisterConverter("", func(value string) reflect.Value {
		return reflect.ValueOf(strings.TrimSpace(value))
	})
	dec.RegisterConverter(types.Twitter{}, func(value string) reflect.Value {
		return reflect.ValueOf(types.ParseTwitter(value))
	})
	return dec
}

/* Thank you StackOverflow https://stackoverflow.com/a/50581032 */
func findAndParseTemplates(rootDir string, funcMap template.FuncMap) (*template.Template, error) {
	cleanRoot := filepath.Clean(rootDir)
	pfx := len(cleanRoot) + 1
	root := template.New("")

	err := filepath.Walk(cleanRoot, func(path string, info os.FileInfo, e1 error) error {
		if !info.IsDir() && strings.HasSuffix(path, ".tmpl") {
			if e1 != nil {
				return e1
			}

			b, e2 := ioutil.ReadFile(path)
			if e2 != nil {
				return e2
			}

			name := path[pfx:]
			t := root.New(name).Funcs(funcMap)
			_, e2 = t.Parse(string(b))
			if e2 != nil {
				return e2
			}
		}

		return nil
	})

	return root, err
}

func loadTemplates(ctx *config.AppContext) error {

	var err error
	funcMap := template.FuncMap{
		"insiderVisible": func() bool { return insiderVisible(ctx) },
		"safeURL": func(s string) template.URL {
			u := strings.TrimSpace(s)
			switch {
			case u == "":
				return ""
			case strings.HasPrefix(u, "/"):
				return template.URL(u)
			case strings.HasPrefix(u, "https://") || strings.HasPrefix(u, "http://"):
				return template.URL(u)
			case strings.HasPrefix(u, "data:image/png;base64,"):
				return template.URL(u)
			default:
				return ""
			}
		},
		"absoluteURL": func(base, path string) string {
			path = strings.TrimSpace(path)
			if path == "" || strings.HasPrefix(path, "http://") || strings.HasPrefix(path, "https://") || strings.HasPrefix(path, "data:") {
				return path
			}
			base = strings.TrimRight(strings.TrimSpace(base), "/")
			if strings.HasPrefix(path, "/") {
				return base + path
			}
			return base + "/" + path
		},
		"safeCSS": func(s string) template.CSS {
			return template.CSS(s)
		},
		"instagramURL": func(s string) template.URL {
			return template.URL(instagramURL(s))
		},
		"githubURL": func(s string) template.URL {
			return template.URL(profileURL(s, "github.com"))
		},
		"linkedinURL": func(s string) template.URL {
			return template.URL(profileURL(s, "linkedin.com/in"))
		},
		"leetcodeURL": func(s string) template.URL {
			return template.URL(profileURL(s, "leetcode.com"))
		},
		"websiteURL": func(s string) template.URL {
			return template.URL(websiteURL(s))
		},
		"speakerPublicPath": func(s *types.Speaker) template.URL {
			return template.URL(whoIsPublicPath(ctx, s))
		},
		"recordingWatchPath": func(recordingID string) template.URL {
			return template.URL(recordingWatchPath(recordingID))
		},
		"confImage": func(tag, base string) template.URL {
			return template.URL(conferenceArtwork(conferenceForArtwork(ctx, tag), base))
		},
		"confOriginal": func(tag, base string) template.URL {
			return template.URL(artwork.Resolve(conferenceForArtwork(ctx, tag), base).Original)
		},
		"confAVIF": func(tag, base string) template.URL {
			return template.URL(artwork.Resolve(conferenceForArtwork(ctx, tag), base).AVIF)
		},
		"confVenueImages":         confVenueImages,
		"conferenceHasVenue":      conferenceHasVenue,
		"archiveTalks":            archiveTalks,
		"archiveResourcesAllowed": archiveResourcesAllowed,
		"avifSibling": func(s string) string {
			u := strings.TrimSpace(s)
			if !strings.HasSuffix(strings.ToLower(u), ".png") {
				return ""
			}
			return u[:len(u)-4] + ".avif"
		},
		"css": func(s string) template.HTML {
			return template.HTML(fmt.Sprintf(`<style type="text/css">%s</style>`, s))
		},
		"isLast": func(index int, count int) bool {
			return index+1 == count
		},
		"ishtml": func(s string) template.HTML {
			return template.HTML(s)
		},
		"hackathonDescription": hackathonDescriptionHTML,
		"hackathonRichText":    hackathonRichTextHTML,
		"mul": func(a, b int) int {
			return a * b
		},
		"int": func(v interface{}) int {
			switch n := v.(type) {
			case int:
				return n
			case uint:
				return int(n)
			case int64:
				return int(n)
			case uint64:
				return int(n)
			default:
				return 0
			}
		},
		"div": func(a, b int) int {
			if b == 0 {
				return 0
			}
			return a / b
		},
		"sub": func(a, b int) int {
			return a - b
		},
		"usub": func(a, b uint) uint {
			if b >= a {
				return 0
			}
			return a - b
		},
		"add": func(a, b int) int {
			return a + b
		},
		"inSlice": func(needle string, haystack []string) bool {
			for _, s := range haystack {
				if s == needle {
					return true
				}
			}
			return false
		},
		"hasPrefix": strings.HasPrefix,
		"lower":     strings.ToLower,
		"trim":      strings.TrimSpace,
		"truncateText": func(s string, limit int) string {
			s = strings.TrimSpace(s)
			if limit <= 0 || len([]rune(s)) <= limit {
				return s
			}
			r := []rune(s)
			return strings.TrimSpace(string(r[:limit])) + "..."
		},
		"limitHotels": func(hotels []*types.Hotel, limit int) []*types.Hotel {
			if limit < 0 || len(hotels) <= limit {
				return hotels
			}
			return hotels[:limit]
		},
		"limitSpeakers": func(speakers []*types.Speaker, limit int) []*types.Speaker {
			if limit < 0 || len(speakers) <= limit {
				return speakers
			}
			return speakers[:limit]
		},
		// dict builds a map[string]any from variadic key/value pairs
		// — enables passing named params to template blocks (e.g.
		// {{ template "cal_picker" (dict "Title" .Name "Start" ...) }}).
		// Errors out at template-exec time on an odd number of args
		// or a non-string key, so misuse fails loudly instead of
		// silently truncating.
		"dict": func(values ...interface{}) (map[string]interface{}, error) {
			if len(values)%2 != 0 {
				return nil, fmt.Errorf("dict requires an even number of arguments")
			}
			m := make(map[string]interface{}, len(values)/2)
			for i := 0; i < len(values); i += 2 {
				k, ok := values[i].(string)
				if !ok {
					return nil, fmt.Errorf("dict key %d not a string", i)
				}
				m[k] = values[i+1]
			}
			return m, nil
		},
		// mapVenue resolves the raw venue slug ("one"/"two"/...) to
		// the human-readable label ("Main Stage" / ...). Thin
		// template-side wrapper around ics.MapVenue so the cal_picker
		// block can render a meaningful Location instead of leaking
		// the internal slug.
		"mapVenue": ics.MapVenue,
		// jsonStr returns a JSON-encoded, double-quoted string —
		// used by event_jsonld.tmpl to safely embed user-supplied
		// titles / descriptions / venue names into a <script
		// type="application/ld+json"> block. template.JS bypasses
		// html/template's JS-context escaping; the JSON itself is
		// already script-safe.
		"eventSEODate":             eventSEODate,
		"conferenceSEODescription": conferenceSEODescription,
		"jsonStr": func(s string) template.JS {
			b, _ := json.Marshal(s)
			return template.JS(b)
		},
		// jsonDate formats a time.Time / *time.Time as a
		// JSON-encoded RFC 3339 string, or `null` when zero / nil.
		"jsonDate": func(t interface{}) template.JS {
			format := func(tt time.Time) template.JS {
				if tt.IsZero() {
					return template.JS("null")
				}
				b, _ := json.Marshal(tt.Format(time.RFC3339))
				return template.JS(b)
			}
			switch v := t.(type) {
			case time.Time:
				return format(v)
			case *time.Time:
				if v == nil {
					return template.JS("null")
				}
				return format(*v)
			}
			return template.JS("null")
		},
		"conferenceSocialCard": func(conf *types.Conf) string {
			return siteSocialCardPath("conference", conf.Tag, conferenceSocialCard(ctx, conf))
		},
		"absoluteSEOURL": absoluteSEOURL,
		// rfc3339 formats a time.Time / *time.Time as RFC 3339.
		// Returns "" for a nil pointer or zero time so templates can
		// safely emit it into a data-* attribute without leaking
		// "0001-01-01T00:00:00Z". Used by the cal_picker block to
		// hand structured timestamps to the JS picker.
		"rfc3339": func(t interface{}) string {
			switch v := t.(type) {
			case nil:
				return ""
			case time.Time:
				if v.IsZero() {
					return ""
				}
				return v.Format(time.RFC3339)
			case *time.Time:
				if v == nil || v.IsZero() {
					return ""
				}
				return v.Format(time.RFC3339)
			default:
				return ""
			}
		},
		"dollars": func(cents int64) string {
			// "%.2f" with the dollars+cents split keeps negative
			// values rendering correctly (e.g. -$1.50). Used by
			// the dashboard affiliate stats — values stored in
			// cents, displayed as $X.XX.
			whole := cents / 100
			frac := cents % 100
			if frac < 0 {
				frac = -frac
			}
			return fmt.Sprintf("%d.%02d", whole, frac)
		},
		"sats": func(sats int64) string {
			// Group with thousands separators so "1,234,567 sats"
			// reads more easily than "1234567". Negative values
			// keep the minus before the digits.
			return groupSatsCommas(sats)
		},
		"satsBitcoin": func(sats int64) template.HTML {
			// Renders sats as BTC decimal notation ("0.00012345"),
			// with the "0." prefix + leading zeros wrapped in a
			// text-gray-400 span so only the significant digits
			// inherit the surrounding paragraph color (green for
			// saved, indigo for earned).
			return formatBitcoinAmount(sats)
		},
		"siteStats": func() siteStatsView {
			return formatSiteStats(getters.FetchSiteStats(ctx))
		},
		"ge": func(a, b int) bool {
			return a >= b
		},
		"mod": func(a, b int) int {
			if b == 0 {
				return 0
			}
			return a % b
		},
		"iterRange": func(start, end int) []int {
			if end <= start {
				return nil
			}
			out := make([]int, 0, end-start+1)
			for i := start; i <= end; i++ {
				out = append(out, i)
			}
			return out
		},
		"ganttLeft": func(times *types.Times, dayMin, dayMax int) float64 {
			if times == nil {
				return 0
			}
			startMin := float64(times.Start.Hour()*60 + times.Start.Minute())
			dayStartMin := float64(dayMin * 60)
			dayWidth := float64((dayMax - dayMin) * 60)
			if dayWidth == 0 {
				return 0
			}
			return (startMin - dayStartMin) / dayWidth * 100
		},
		"ganttWidth": func(times *types.Times, dayMin, dayMax int) float64 {
			if times == nil || times.End == nil {
				return 0
			}
			startMin := float64(times.Start.Hour()*60 + times.Start.Minute())
			endMin := float64(times.End.Hour()*60 + times.End.Minute())
			dayWidth := float64((dayMax - dayMin) * 60)
			if dayWidth == 0 {
				return 0
			}
			return (endMin - startMin) / dayWidth * 100
		},
		"hourPct": func(hour, dayMin, dayMax int) float64 {
			width := float64(dayMax - dayMin)
			if width == 0 {
				return 0
			}
			return float64(hour-dayMin) / width * 100
		},
		"shiftStartHHMM": func(s *types.WorkShift) string {
			if s == nil || s.ShiftTime == nil {
				return ""
			}
			return s.ShiftTime.Start.Format("15:04")
		},
		"shiftEndHHMM": func(s *types.WorkShift) string {
			if s == nil || s.ShiftTime == nil || s.ShiftTime.End == nil {
				return ""
			}
			return s.ShiftTime.End.Format("15:04")
		},
		"spacesURL": func(key string) string {
			return spaces.PublicURL(key)
		},
		"satelliteTimeLabel":    satelliteEventTimeLabel,
		"satelliteInputTime":    satelliteEventInputTime,
		"satelliteFormValue":    satelliteFormValue,
		"satelliteFormStartsAt": satelliteFormStartsAt,
		"satelliteFormEndsAt":   satelliteFormEndsAt,
		"formatHourMin":         FormatHourMin,
		"hourLabels":            HourLabels,
		"venueChipClass":        VenueChipClasses,
		"venueLabel": func(raw string) string {
			// Resolves the raw venue slug ("one" / "two" / "three")
			// to the human-readable stage label. Falls back to the
			// raw value when the mapping doesn't recognize it, so
			// custom venues from older confs still render
			// something sensible.
			if label := ics.MapVenue(raw); label != "" {
				return label
			}
			return raw
		},
		"agendaSessionsForVenue":   agendaSessionsForVenue,
		"agendaTypeClass":          agendaTypeClass,
		"agendaTypeLabel":          agendaTypeLabel,
		"agendaDayHeight":          agendaDayHeight,
		"agendaSessionTop":         agendaSessionTop,
		"agendaSessionHeight":      agendaSessionHeight,
		"agendaHourMarks":          agendaHourMarks,
		"seasonPassSalesAvailable": func() bool { return getters.SeasonPassSalesAvailable(ctx) },
		"seasonPassArtwork":        func() []seasonPassDestination { return seasonWalletArtwork(ctx) },
		"seasonTicketDots":         seasonTicketDots,
		"seasonPassUpgrades":       func(pass *getters.SeasonPass) []SeasonUpgrade { return seasonPresentationUpgrades(ctx, pass) },
		"navConfs": func() NavConfList {
			return buildNavConfList(ctx)
		},
		"conferenceIsLive": func(conf *types.Conf) bool {
			if conf == nil || ctx == nil || ctx.DB == nil {
				return false
			}
			broadcast, err := getters.GetConferenceBroadcast(ctx, conf.Ref)
			if err != nil {
				ctx.Err.Printf("/%s navigation broadcast lookup failed: %s", conf.Tag, err)
				return false
			}
			return broadcast != nil && recordingBroadcastIsLive(&broadcast.RecordingBroadcast, time.Now())
		},
		"sponsorTiers": func(conf *types.Conf) []*SponsorTier {
			if conf == nil {
				return nil
			}
			return SponsorTiersForConf(ctx, conf.Ref)
		},
		"sponsorDisplayRank":          sponsorDisplayRank,
		"showTicketPriceIncreaseDate": showTicketPriceIncreaseDate,
		"sponsorBanner": func(conf *types.Conf) []*types.Sponsorship {
			if conf == nil {
				return nil
			}
			return SponsorBannerForConf(ctx, conf.Ref)
		},
		"merchPrimaryImage":       merchPrimaryImage,
		"merchImage":              merchImage,
		"merchSocialImage":        merchSocialImage,
		"merchSocialImageWidth":   merchSocialImageWidth,
		"merchSocialImageHeight":  merchSocialImageHeight,
		"merchImageSocialPreview": merchImageSocialPreview,
		"merchSEODescription":     merchSEODescription,
		"shopSEOImage":            shopSEOImage,
		"merchProductStock":       merchProductStock,
		"shopOrderItemImage": func(item *types.ShopOrderItem) string {
			if item != nil && item.BadgeCanvas == nil && strings.TrimSpace(item.ImageObjectKey) == "" && item.SaleConferenceTag != "" {
				return conferenceArtwork(conferenceForArtwork(ctx, item.SaleConferenceTag), "leading")
			}
			return shopOrderItemImage(item)
		},
		"shopFulfillmentLabel":        shopFulfillmentLabel,
		"shopOrderHasFulfillment":     shopOrderHasFulfillment,
		"shopOrderFulfillmentSummary": shopOrderFulfillmentSummary,
		"merchPrice":                  merchPrice,
		"merchMoney":                  merchMoney,
		"ticketCheckoutMoney":         ticketCheckoutMoney,
		"merchInches":                 merchInches,
		"merchSats":                   merchSats,
		"merchDecimal":                merchDecimal,
		"merchObjectURL":              merchObjectURL,
		"merchUSDQuote":               merchUSDQuote,
		"merchVariantPrice":           merchVariantPrice,
		"merchVariantAvailable": func(v *types.MerchVariant) bool {
			return merchVariantAvailable(v, 1)
		},
		"merchProductSoldOut":  merchProductSoldOut,
		"orgPathRef":           organizationPathRef,
		"orgMembershipPathRef": organizationMembershipPathRef,
		"merchJSON":            merchJSON,
		"isShopPage": func(v any) bool {
			_, ok := v.(*shopPage)
			return ok
		},
		"speakerPhoto": func(photo string) string {
			if photo == "" {
				return spaces.PublicURL("speakers/default.avif")
			}
			return spaces.PublicURL("speakers/" + photo)
		},
		"talkClipart": func(filename string) string {
			// Empty filename → empty URL so templates render a
			// broken/empty image rather than a "talks/" path that
			// 404s. Most call sites already gate on the field
			// being non-empty before rendering the <img> at all.
			if filename == "" {
				return ""
			}
			return spaces.PublicURL("talks/" + filename)
		},
		"inviteLink": func(p *types.Proposal) string {
			if p == nil {
				return ""
			}
			return helpers.InviteLink(ctx, p.ID, p.InviteToken)
		},
		"formatTime":     formatRunOfShowTime,
		"signedMinutes":  formatSignedMinutes,
		"shirtSizes":     types.ShirtSizeOptions,
		"shirtSizeCode":  types.ShirtSizeChoiceCode,
		"shirtSizeLabel": types.ShirtSizeLabel,
		"inDev": func() bool {
			return !ctx.Env.Prod
		},
		"isFuture": func(t time.Time) bool {
			return t.After(time.Now())
		},
	}
	for key, value := range localeTemplateFunctions("en") {
		funcMap[key] = value
	}
	ctx.TemplateCache, err = findAndParseTemplates("templates", funcMap)
	if err != nil {
		return err
	}
	ctx.LocalizedTemplates = map[string]*template.Template{}
	for language := range conferenceCatalog.Messages {
		if language == "en" {
			continue
		}
		localized, err := ctx.TemplateCache.Clone()
		if err != nil {
			return err
		}
		ctx.LocalizedTemplates[language] = localized.Funcs(localeTemplateFunctions(language))
	}
	return nil
}

func contains(list []string, item string) bool {
	for _, x := range list {
		if item == x {
			return true
		}
	}
	return false
}

func findTicket(app *config.AppContext, tixID string) (*types.ConfTicket, *types.Conf) {
	confs, err := getters.ListConfs(app)
	if err != nil {
		app.Err.Printf("unable to find ticket?? %s", err)
		return nil, nil
	}

	for _, conf := range confs {
		for _, tix := range conf.Tickets {
			if tix.ID == tixID {
				return tix, conf
			}
		}
	}

	return nil, nil
}

func determineTixKind(tixSlug string) (string, string, error) {
	tixParts := strings.Split(tixSlug, "+")
	if len(tixParts) != 1 && len(tixParts) != 2 {
		return "", "", fmt.Errorf("invalid ticket slug %s", tixSlug)
	}
	if len(tixParts) == 1 {
		return tixParts[0], types.TicketTypeGeneral, nil
	}
	switch tixParts[1] {
	case types.TicketTypeLocal, types.TicketTypeStudent:
		return tixParts[0], tixParts[1], nil
	case "sponsor", types.TicketTypeSponsored:
		return tixParts[0], types.TicketTypeSponsored, nil
	default:
		return "", "", fmt.Errorf("type %s is not supported", tixParts[1])
	}
}

func determineTixSelection(ctx *config.AppContext, tixSlug string) (*types.Conf, *types.ConfTicket, string, error) {
	tixID, ticketKind, err := determineTixKind(tixSlug)
	if err != nil {
		return nil, nil, "", err
	}
	tix, conf := findTicket(ctx, tixID)
	if tix == nil {
		return nil, nil, "", fmt.Errorf("Unable to find tix %s", tixID)
	}
	if tix.Evergreen && strings.Contains(tixSlug, "+") {
		return nil, nil, "", fmt.Errorf("evergreen tickets use their own checkout link")
	}
	if !tix.Evergreen && (ticketKind == types.TicketTypeLocal || ticketKind == types.TicketTypeStudent) {
		var mapped *types.ConfTicket
		for _, option := range conf.Tickets {
			if option.Evergreen && option.TicketKind == ticketKind {
				mapped = option
				if !option.Disabled {
					break
				}
			}
		}
		if mapped != nil {
			tix = mapped
		}
	}

	if tix.Evergreen {
		ticketKind = tix.TicketKind
	}
	return conf, tix, ticketKind, nil
}

func determineTixPrice(ctx *config.AppContext, tixSlug string) (*types.Conf, *types.ConfTicket, uint, string, error) {
	conf, tix, ticketKind, err := determineTixSelection(ctx, tixSlug)
	if err != nil {
		return nil, nil, 0, "", err
	}
	if tix.Evergreen {
		return conf, tix, tix.StandardPrice(), ticketKind, nil
	}
	if ticketKind == types.TicketTypeStudent {
		if tix.StudentPrice == nil || *tix.StudentPrice == 0 {
			return nil, nil, 0, "", fmt.Errorf("student tickets are not available")
		}
		return conf, tix, *tix.StudentPrice, ticketKind, nil
	}
	if ticketKind == types.TicketTypeLocal {
		if tix.Local == 0 {
			return nil, nil, 0, "", fmt.Errorf("local tickets are not available")
		}
		return conf, tix, tix.Price(true), ticketKind, nil
	}
	return conf, tix, tix.Price(false), ticketKind, nil
}

/* Find ticket where current sold + date > inputs */
func findCurrTix(conf *types.Conf, soldCount uint) *types.ConfTicket {
	return types.CurrentConfTicketAt(conf.Tickets, soldCount, time.Now())
}

/* Find ticket where current sold + date > inputs */
func findMaxTix(conf *types.Conf) *types.ConfTicket {
	var result *types.ConfTicket
	for _, t := range conf.Tickets {
		if t == nil || t.Evergreen || t.Disabled {
			continue
		}
		if result == nil || t.StandardPrice() > result.StandardPrice() {
			result = t
		}
	}
	return result
}

func showTicketPriceIncreaseDate(conf *types.Conf, tix *types.ConfTicket) bool {
	if conf == nil || tix == nil || tix.SalesEndAt.IsZero() {
		return false
	}
	return tix.SalesEndAt.Before(conf.StartDate)
}

func conferenceArtwork(conf *types.Conf, base string) string {
	src := artwork.Resolve(conf, base).Web()
	if src == "" && conf != nil && base == "leading" {
		return artwork.Placeholder
	}
	return src
}
func confImagePath(tag, base string) string {
	return conferenceArtwork(&types.Conf{Tag: tag}, base)
}
func conferenceForArtwork(ctx *config.AppContext, tag string) *types.Conf {
	if ctx != nil && ctx.DB != nil {
		if confs, err := cachedConfs(ctx); err == nil {
			for _, conf := range confs {
				if conf.Tag == tag {
					return conf
				}
			}
		}
	}
	return &types.Conf{Tag: tag}
}

func confVenueImages(tag string) []string {
	images := make([]string, 0, 4)
	for _, base := range []string{"one", "two", "three", "four"} {
		if src := confImagePath(tag, base); src != "" {
			images = append(images, src)
		}
	}
	return images
}

// Routes sets up the routes for the application
// siteStatsView is the about-page-friendly shape of the cached site
// stats, exposed to templates via the {{ siteStats }} function.
type siteStatsView struct {
	Confs     int    // raw integer — no rounding (e.g. "14")
	Talks     string // rounded down to nearest 50 with "+" suffix (e.g. "400+")
	Attendees string // same, formatted as "X.Yk+" once over 1000 (e.g. "3.2k+")
}

func formatSiteStats(s getters.SiteStatsValues) siteStatsView {
	return siteStatsView{
		Confs:     s.PastConfs,
		Talks:     formatRoundedDownPlus(s.PastTalks),
		Attendees: formatRoundedDownPlus(s.Attendees),
	}
}

// formatRoundedDownPlus floors n to the nearest 50, then renders with a
// "+" suffix. Above 1000 it switches to "X.Yk+" (one decimal, trailing
// zero trimmed).
func formatRoundedDownPlus(n int) string {
	if n < 50 {
		return strconv.Itoa(n)
	}
	r := (n / 50) * 50
	if r >= 1000 {
		whole := r / 1000
		hundreds := (r % 1000) / 100
		if hundreds == 0 {
			return fmt.Sprintf("%dk+", whole)
		}
		return fmt.Sprintf("%d.%dk+", whole, hundreds)
	}
	return fmt.Sprintf("%d+", r)
}

// statusRecorder wraps http.ResponseWriter so requestLog can read the
// final status code after the handler returns. WriteHeader stores the
// code and forwards; if the handler never calls WriteHeader explicitly,
// we default to 200 (matching net/http's behavior).
type statusRecorder struct {
	http.ResponseWriter
	status      int
	bytes       int64
	wroteHeader bool
}

func (s *statusRecorder) WriteHeader(code int) {
	if s.wroteHeader {
		return
	}
	s.status = code
	s.wroteHeader = true
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Write(b []byte) (int, error) {
	if !s.wroteHeader {
		s.WriteHeader(http.StatusOK)
	}
	n, err := s.ResponseWriter.Write(b)
	s.bytes += int64(n)
	return n, err
}

func (s *statusRecorder) Flush() {
	if flusher, ok := s.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func requestID(r *http.Request) string {
	if r == nil {
		return ""
	}
	return requestid.From(r.Context())
}

func requestLogPath(r *http.Request) string {
	if r == nil || r.URL == nil {
		return ""
	}
	if strings.HasPrefix(r.URL.Path, "/sponsor-invites/") {
		return "/sponsor-invites/[redacted]"
	}
	return r.URL.Path
}

// requestLog is a middleware that logs each incoming request's start
// and completion (method, path, status, duration). It also emits watchdog
// messages while a request is still running so hung requests are visible
// even when they never reach completion logging.
func requestLog(ctx *config.AppContext, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/static/") {
			h.ServeHTTP(w, r)
			return
		}
		start := time.Now()
		id := requestid.New()
		r = r.WithContext(requestid.With(r.Context(), id))
		w.Header().Set("X-Request-ID", id)
		done := make(chan struct{})
		go requestWatchdog(ctx, r, id, start, done)

		remote := strings.TrimSpace(r.Header.Get("X-Forwarded-For"))
		if remote == "" {
			remote = r.RemoteAddr
		} else if idx := strings.Index(remote, ","); idx >= 0 {
			remote = strings.TrimSpace(remote[:idx])
		}
		ctx.Infos.Printf("→ request id=%s method=%s path=%s remote=%s", id, r.Method, requestLogPath(r), remote)
		sr := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		defer func() {
			close(done)
			ctx.Infos.Printf("← request id=%s method=%s path=%s status=%d bytes=%d duration=%s", id, r.Method, requestLogPath(r), sr.status, sr.bytes, time.Since(start))
		}()
		h.ServeHTTP(sr, r)
	})
}

func requestWatchdog(ctx *config.AppContext, r *http.Request, id string, start time.Time, done <-chan struct{}) {
	for _, threshold := range []time.Duration{10 * time.Second, 30 * time.Second, 60 * time.Second} {
		timer := time.NewTimer(time.Until(start.Add(threshold)))
		select {
		case <-done:
			timer.Stop()
			return
		case <-timer.C:
			logSlowRequest(ctx, r, id, start)
		}
	}
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-done:
			return
		case <-ticker.C:
			logSlowRequest(ctx, r, id, start)
		}
	}
}

func logSlowRequest(ctx *config.AppContext, r *http.Request, id string, start time.Time) {
	if ctx == nil || ctx.DB == nil {
		return
	}
	stats := ctx.DB.Stat()
	ctx.Err.Printf("request still running id=%s method=%s path=%s duration=%s db_acquired=%d db_idle=%d db_constructing=%d db_total=%d db_max=%d db_acquires=%d db_empty_acquires=%d db_canceled_acquires=%d db_acquire_wait=%s db_empty_acquire_wait=%s",
		id, r.Method, requestLogPath(r), time.Since(start).Round(time.Millisecond),
		stats.AcquiredConns(), stats.IdleConns(), stats.ConstructingConns(), stats.TotalConns(), stats.MaxConns(),
		stats.AcquireCount(), stats.EmptyAcquireCount(), stats.CanceledAcquireCount(),
		stats.AcquireDuration().Round(time.Millisecond), stats.EmptyAcquireWaitTime().Round(time.Millisecond))
}

func redirectTrailingSlash(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if (r.Method == http.MethodGet || r.Method == http.MethodHead) && r.URL.Path != "/" && !strings.HasPrefix(r.URL.Path, "/static/") && strings.HasSuffix(r.URL.Path, "/") {
			target := *r.URL
			target.Path = strings.TrimRight(r.URL.Path, "/")
			target.RawPath = ""
			http.Redirect(w, r, target.String(), http.StatusPermanentRedirect)
			return
		}
		h.ServeHTTP(w, r)
	})
}

func Routes(app *config.AppContext) (http.Handler, error) {
	r := mux.NewRouter()
	// Register /passes/checkout before the event /{conf}/checkout route.
	registerSeasonPassRoutes(r, app)
	registerEventTracks(r, app)
	metrics := appmetrics.New("btcpp_web", func() ([]types.BusinessMetricCount, error) {
		return getters.ListBusinessMetricCounts(app)
	})
	metrics.RegisterDBPool(app.DB)
	r.Handle("/metrics", metrics.Handler(app.Env.MetricsToken)).Methods(http.MethodGet)
	r.Use(metrics.Middleware)

	err := loadTemplates(app)
	if err != nil {
		return r, err
	}
	// Prime the public conference snapshot before serving traffic. Subsequent
	// refreshes are stale-while-revalidate, so navigation and 404s never join a
	// connection-pool queue merely because the cache TTL elapsed.
	if app.DB != nil {
		if _, err := cachedConfs(app); err != nil && app.Err != nil {
			app.Err.Printf("warm conference cache: %s", err)
		}
	}

	err = addFaviconRoutes(r)
	if err != nil {
		return r, err
	}

	registerTickerWidgets(r, app)

	/* Handle 404s */
	r.NotFoundHandler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handle404(w, r, app)
	})

	// Register the versioned API before broad conference and catch-all routes.
	api.Register(r, app)
	registerEmailDirectory(r, app)
	registerPublishingRoutes(r, app)
	registerInsiderTipRoutes(r, app)
	r.HandleFunc("/api/internal/insider/ticket-benefit", func(w http.ResponseWriter, r *http.Request) { ReadInsiderTicketBenefit(w, r, app) }).Methods(http.MethodPost)
	r.HandleFunc("/insider/ticket-benefit/{ticket}", func(w http.ResponseWriter, r *http.Request) { RedeemInsiderTicketBenefit(w, r, app) }).Methods(http.MethodGet)
	r.HandleFunc("/api/internal/insider/checkouts/{request}", func(w http.ResponseWriter, r *http.Request) { ReadInsiderCheckout(w, r, app) }).Methods(http.MethodGet)
	r.HandleFunc("/api/internal/insider/contributors", func(w http.ResponseWriter, r *http.Request) { ListInsiderContributors(w, r, app) }).Methods(http.MethodGet)
	r.HandleFunc("/api/internal/insider/subscriber-projections", func(w http.ResponseWriter, r *http.Request) {
		ApplyInsiderSubscriberProjection(w, r, app)
	}).Methods(http.MethodPost)
	r.HandleFunc("/api/internal/insider/subscriptions/status", func(w http.ResponseWriter, r *http.Request) { ManageInsiderSubscription(w, r, app) }).Methods(http.MethodPost)
	r.HandleFunc("/api/internal/insider/subscriptions/cancel", func(w http.ResponseWriter, r *http.Request) { CancelInsiderSubscription(w, r, app) }).Methods(http.MethodPost)
	r.HandleFunc("/api/internal/insider/checkouts", func(w http.ResponseWriter, r *http.Request) {
		CreateInsiderCheckout(w, r, app)
	}).Methods(http.MethodPost)

	// Set up the routes, we'll have one page per course
	r.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		RenderPage(w, r, app, "index")
	}).Methods("GET")

	// SEO endpoints — robots policy at site root + dynamic sitemap
	// rebuilt from the confs cache on each request.
	r.HandleFunc("/robots.txt", func(w http.ResponseWriter, r *http.Request) {
		Robots(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/llms.txt", LLMSText).Methods("GET")
	r.HandleFunc("/sitemap.xml", func(w http.ResponseWriter, r *http.Request) {
		Sitemap(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/developers/api", func(w http.ResponseWriter, r *http.Request) {
		DevelopersAPI(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/navigation/account", func(w http.ResponseWriter, r *http.Request) {
		SiteAccountNavigation(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/events", func(w http.ResponseWriter, r *http.Request) {
		RenderPage(w, r, app, "timeline")
	}).Methods("GET")
	r.HandleFunc("/timeline", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/events", http.StatusMovedPermanently)
	}).Methods("GET")

	/* List of 'normie' pages */
	for _, page := range pages {
		/* Normie Pages */
		renderPage := page
		r.HandleFunc("/"+renderPage, func(w http.ResponseWriter, r *http.Request) {
			RenderPage(w, r, app, renderPage)
		}).Methods("GET")
	}

	/* Theme aliases — keyword URLs that map to a specific edition
	   ("ecash" was Berlin 24, "mempool" was ATX 25, etc.). Kept
	   alive for legacy share links and for vanity URLs that don't
	   match a conf tag. Self-aliases (berlin23 → /conf/berlin23,
	   etc.) used to live here too but now resolve natively via the
	   /{conf} catch-all registered near the end of this router. */
	r.HandleFunc("/ecash", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/berlin24", http.StatusMovedPermanently)
	}).Methods("GET")
	r.HandleFunc("/mempool", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/atx25", http.StatusMovedPermanently)
	}).Methods("GET")
	r.HandleFunc("/lightning", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/berlin25", http.StatusMovedPermanently)
	}).Methods("GET")
	r.HandleFunc("/exploits", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/floripa26", http.StatusMovedPermanently)
	}).Methods("GET")
	r.HandleFunc("/talks", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/", http.StatusSeeOther)
	}).Methods("GET")
	/* /conf/* legacy paths — 301 to the new short form. Captures
	   /conf/{tag}, /conf/{tag}/talks, /conf/{tag}/talk/{anchor}/calendar.ics,
	   /conf/{tag}/success. The handler relocates the leading "/conf"
	   prefix; any preserved query string + hash fragment carries
	   through (the fragment never reaches the server but the
	   browser preserves it across a 301). */
	r.HandleFunc("/{conf}/live", func(w http.ResponseWriter, r *http.Request) { ConferenceLive(w, r, app) }).Methods("GET")
	r.HandleFunc("/conf/{conf}/live", redirectStripConfPrefix).Methods("GET")
	r.HandleFunc("/{conf}/live/status", func(w http.ResponseWriter, r *http.Request) { ConferenceLiveStatus(w, r, app) }).Methods("GET")
	r.HandleFunc("/conf/{conf}/live/status", redirectStripConfPrefix).Methods("GET")
	r.HandleFunc("/conf/{conf}", func(w http.ResponseWriter, r *http.Request) {
		redirectStripConfPrefix(w, r)
	}).Methods("GET")
	r.HandleFunc("/conf/{conf}/talks", func(w http.ResponseWriter, r *http.Request) {
		params := mux.Vars(r)
		redirectToConfAgenda(w, r, params["conf"])
	}).Methods("GET")
	r.HandleFunc("/conf/{conf}/talk/{anchor}/calendar.ics", func(w http.ResponseWriter, r *http.Request) {
		redirectStripConfPrefix(w, r)
	}).Methods("GET")
	r.HandleFunc("/conf/{conf}/success", func(w http.ResponseWriter, r *http.Request) {
		redirectStripConfPrefix(w, r)
	}).Methods("GET")

	r.HandleFunc("/volunteer", func(w http.ResponseWriter, r *http.Request) {
		RenderVolunteers(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/volunteer/confirm", func(w http.ResponseWriter, r *http.Request) {
		VolunteerApplicationConfirmation(w, r, app)
	}).Methods("GET", "POST")
	r.HandleFunc("/volunteer/confirm/resend", func(w http.ResponseWriter, r *http.Request) {
		VolunteerApplicationConfirmationResend(w, r, app)
	}).Methods("POST")

	r.HandleFunc("/volunteer/{conf}", func(w http.ResponseWriter, r *http.Request) {
		RenderVolunteerConf(w, r, app)
	}).Methods("GET", "POST")

	r.HandleFunc("/talk", func(w http.ResponseWriter, r *http.Request) {
		RenderSpeakers(w, r, app)
	}).Methods("GET")

	r.HandleFunc("/talk/{conf}", func(w http.ResponseWriter, r *http.Request) {
		RenderSpeakerConf(w, r, app)
	}).Methods("GET", "POST")

	r.HandleFunc("/whois", func(w http.ResponseWriter, r *http.Request) {
		RenderWhoIs(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/whois/{speaker}/key.{format:asc|gpg}", func(w http.ResponseWriter, r *http.Request) {
		RenderWhoIsPGPKeys(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/whois/{speaker}/keys/{fingerprint:[0-9A-Fa-f]+}.{format:asc|gpg}", func(w http.ResponseWriter, r *http.Request) {
		RenderWhoIsPGPKeys(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/whois/{speaker}/badges", func(w http.ResponseWriter, r *http.Request) {
		RenderWhoIsBadges(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/whois/{speaker}/archive", func(w http.ResponseWriter, r *http.Request) {
		RenderWhoIsArchive(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/whois/{speaker}", func(w http.ResponseWriter, r *http.Request) {
		RenderWhoIsProfile(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/organizations/{organizationID}", func(w http.ResponseWriter, r *http.Request) {
		RenderOrganizationProfile(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/watch/{recordingID}", func(w http.ResponseWriter, r *http.Request) {
		RecordingWatch(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/watch/{recordingID}/status", func(w http.ResponseWriter, r *http.Request) {
		RecordingWatchStatus(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/live/status", func(w http.ResponseWriter, r *http.Request) {
		LiveStatus(w, r, app)
	}).Methods("GET")

	r.HandleFunc("/contact", func(w http.ResponseWriter, r *http.Request) {
		ContactPage(w, r, app)
	}).Methods("GET", "POST")

	r.HandleFunc("/sponsor", func(w http.ResponseWriter, r *http.Request) {
		SponsorPage(w, r, app)
	}).Methods("GET", "POST")

	r.HandleFunc("/tix/{tix}/collect-email", func(w http.ResponseWriter, r *http.Request) {
		HandleCheckout(w, r, app)
	}).Methods("GET", "POST")
	r.HandleFunc("/tix/{tix}/checkout", func(w http.ResponseWriter, r *http.Request) {
		HandleCheckout(w, r, app)
	}).Methods("GET", "POST")
	r.HandleFunc("/{conf}/checkout", func(w http.ResponseWriter, r *http.Request) {
		ConferenceCheckout(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/tix/{tix}/apply-discount", func(w http.ResponseWriter, r *http.Request) {
		HandleDiscount(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/tix/{tix}/tax-quote", func(w http.ResponseWriter, r *http.Request) {
		TicketTaxQuote(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/conf-reload", func(w http.ResponseWriter, r *http.Request) {
		ReloadConf(w, r, app)
	}).Methods("GET")
	registerCheckInUpgradeRoutes(r, app)
	r.HandleFunc("/check-in/{ticket}", func(w http.ResponseWriter, r *http.Request) {
		CheckIn(w, r, app)
	}).Methods("GET", "POST")
	r.HandleFunc("/check-in/{ticket}/pickups", func(w http.ResponseWriter, r *http.Request) {
		CheckInPickups(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/check-in/{ticket}/merch/{itemID}", func(w http.ResponseWriter, r *http.Request) {
		CheckInMerchPickup(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/dev/check-in", func(w http.ResponseWriter, r *http.Request) {
		DevCheckInPreviewIndex(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/dev/check-in/{ticket}", func(w http.ResponseWriter, r *http.Request) {
		DevCheckInPreview(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/dev/merch-social-card", func(w http.ResponseWriter, r *http.Request) {
		DevMerchSocialCardPreview(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/dev/site-social-card", func(w http.ResponseWriter, r *http.Request) {
		DevSiteSocialCardPreview(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/social-cards/{kind}.jpg", func(w http.ResponseWriter, r *http.Request) {
		ServeSiteSocialCard(w, r, app)
	}).Methods("GET", "HEAD")
	r.HandleFunc("/social-cards/{kind}/{slug}.jpg", func(w http.ResponseWriter, r *http.Request) {
		ServeSiteSocialCard(w, r, app)
	}).Methods("GET", "HEAD")

	r.HandleFunc("/i/{conf}/sendcal", func(w http.ResponseWriter, r *http.Request) {
		if id := requireConfAdmin(w, r, app); id == nil {
			return
		}
		SendCals(w, r, app)
	}).Methods("GET", "POST")

	AddMediaRoutes(r, app)

	r.HandleFunc("/ticket/{ticket}", func(w http.ResponseWriter, r *http.Request) {
		Ticket(w, r, app)
	}).Methods("GET")

	r.HandleFunc("/ticket/{ticket}/pdf", func(w http.ResponseWriter, r *http.Request) {
		TicketPDF(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/ticket/{ticket}/details", func(w http.ResponseWriter, r *http.Request) {
		TicketAttendeeDetails(w, r, app)
	}).Methods("GET", "POST")

	/* Register routes for newsletters */
	missives.RegisterNewsletterHandlers(r, app)
	emails.RegisterEndpoints(r, app)

	/* Setup stripe! */
	stripe.Key = app.Env.StripeKey
	r.HandleFunc("/callback/stripe", func(w http.ResponseWriter, r *http.Request) {
		StripeCallback(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/callback/opennode", func(w http.ResponseWriter, r *http.Request) {
		OpenNodeCallback(w, r, app)
	}).Methods("GET", "POST")
	r.HandleFunc("/callback/services/opennode", func(w http.ResponseWriter, r *http.Request) {
		ServiceOpenNodeCallback(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/services/quotes/{quote}", func(w http.ResponseWriter, r *http.Request) {
		ServiceQuoteReview(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/services/alerts/manage", func(w http.ResponseWriter, r *http.Request) {
		AlertsStripeManage(w, r, app)
	}).Methods("GET", "POST")
	r.HandleFunc("/services/alerts/payment-method", func(w http.ResponseWriter, r *http.Request) {
		AlertsPaymentMethod(w, r, app)
	}).Methods("GET", "POST")
	r.HandleFunc("/services/alerts/upgrade/{quote}", func(w http.ResponseWriter, r *http.Request) {
		AlertsStripeUpgrade(w, r, app)
	}).Methods("GET", "POST")
	r.HandleFunc("/services/alerts/decrease/{quote}", func(w http.ResponseWriter, r *http.Request) {
		AlertsStripeDecrease(w, r, app)
	}).Methods("GET", "POST")
	r.HandleFunc("/services/alerts/renew/{invoice}", func(w http.ResponseWriter, r *http.Request) {
		AlertsStripeRenew(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/services/alerts/checkout/{checkout}", func(w http.ResponseWriter, r *http.Request) {
		AlertsStripeReturn(w, r, app)
	}).Methods("GET", "POST")
	r.HandleFunc("/services/alerts/subscribe", func(w http.ResponseWriter, r *http.Request) {
		AlertsStripeStart(w, r, app)
	}).Methods("GET", "POST")
	r.HandleFunc("/services/alerts/prepay", func(w http.ResponseWriter, r *http.Request) {
		AlertsBitcoinStart(w, r, app)
	}).Methods("GET", "POST")
	r.HandleFunc("/services/quotes/{quote}/confirm", func(w http.ResponseWriter, r *http.Request) {
		ServiceQuoteConfirm(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/expeditions/bookings/{booking}", func(w http.ResponseWriter, r *http.Request) { ExpeditionBooking(w, r, app) }).Methods("GET")
	r.HandleFunc("/expeditions/bookings/{booking}/installments/{number}", func(w http.ResponseWriter, r *http.Request) { ExpeditionInstallment(w, r, app) }).Methods("GET", "POST")
	r.HandleFunc("/admin/antarctica/bookings", func(w http.ResponseWriter, r *http.Request) { AdminExpeditionBookings(w, r, app) }).Methods("GET")
	r.HandleFunc("/admin/antarctica/bookings/{booking}", func(w http.ResponseWriter, r *http.Request) { AdminExpeditionBookings(w, r, app) }).Methods("GET", "POST")
	r.HandleFunc("/expeditions/admin/bookings/{booking}", func(w http.ResponseWriter, r *http.Request) { ExpeditionBookingAudit(w, r, app) }).Methods("GET")
	r.HandleFunc("/antarctica", func(w http.ResponseWriter, r *http.Request) { AntarcticaLanding(w, r, app) }).Methods("GET")
	r.HandleFunc("/expeditions/antarctica/checkout", func(w http.ResponseWriter, r *http.Request) { AntarcticaCheckout(w, r, app) }).Methods("GET", "POST")
	r.HandleFunc("/expeditions/antarctica/waitlist", func(w http.ResponseWriter, r *http.Request) { AntarcticaWaitlist(w, r, app) }).Methods("GET", "POST")
	r.HandleFunc("/expeditions/antarctica/terms", func(w http.ResponseWriter, r *http.Request) { AntarcticaTerms(w, r, app) }).Methods("GET")
	r.HandleFunc("/services/orders/{order}", func(w http.ResponseWriter, r *http.Request) {
		ServiceOrder(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/services/orders/{order}/pay", func(w http.ResponseWriter, r *http.Request) {
		ServiceOrderPay(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/callbacks/easyship", func(w http.ResponseWriter, r *http.Request) {
		EasyshipCallback(w, r, app)
	}).Methods("POST")

	/* Internal pages */
	r.HandleFunc("/{conf}/volcoord", func(w http.ResponseWriter, r *http.Request) {
		VolAdmin(w, r, app)
	}).Methods("GET")

	r.HandleFunc("/{conf}/volcoord/add", func(w http.ResponseWriter, r *http.Request) { VolAdminAdd(w, r, app) }).Methods("POST")
	r.HandleFunc("/{conf}/volcoord/send-orientation", func(w http.ResponseWriter, r *http.Request) {
		SendVolOrientation(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/volcoord/orientation", func(w http.ResponseWriter, r *http.Request) {
		VolAdminScheduleOrientation(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/volcoord/sendcal", func(w http.ResponseWriter, r *http.Request) {
		if id := requireConfVolcoord(w, r, app); id == nil {
			return
		}
		SendVolCals(w, r, app)
	}).Methods("POST")

	r.HandleFunc("/{conf}/volcoord/promote", func(w http.ResponseWriter, r *http.Request) {
		VolAdminPromote(w, r, app)
	}).Methods("POST")

	r.HandleFunc("/{conf}/volcoord/auto-assign", func(w http.ResponseWriter, r *http.Request) {
		VolAdminAutoAssign(w, r, app)
	}).Methods("POST")

	r.HandleFunc("/{conf}/volcoord/remind-pending-shifts", func(w http.ResponseWriter, r *http.Request) {
		VolAdminRemindPendingShifts(w, r, app)
	}).Methods("POST")

	r.HandleFunc("/{conf}/volcoord/self-schedule", func(w http.ResponseWriter, r *http.Request) {
		VolAdminSelfScheduleUpdate(w, r, app)
	}).Methods("POST")

	r.HandleFunc("/{conf}/volcoord/shifts", func(w http.ResponseWriter, r *http.Request) {
		VolAdminShifts(w, r, app)
	}).Methods("GET")

	r.HandleFunc("/{conf}/volcoord/shifts/new", func(w http.ResponseWriter, r *http.Request) {
		VolAdminCreateShift(w, r, app)
	}).Methods("POST")

	r.HandleFunc("/{conf}/volcoord/shifts/gen", func(w http.ResponseWriter, r *http.Request) {
		VolAdminGenWorkShifts(w, r, app)
	}).Methods("POST")

	r.HandleFunc("/{conf}/volcoord/shifts/{shiftRef}/reschedule", func(w http.ResponseWriter, r *http.Request) {
		VolShiftReschedule(w, r, app)
	}).Methods("POST")

	r.HandleFunc("/{conf}/volcoord/shifts/{shiftRef}/update", func(w http.ResponseWriter, r *http.Request) {
		VolAdminUpdateShift(w, r, app)
	}).Methods("POST")

	r.HandleFunc("/{conf}/volcoord/shifts/{shiftRef}/delete", func(w http.ResponseWriter, r *http.Request) {
		VolAdminDeleteShift(w, r, app)
	}).Methods("POST")

	r.HandleFunc("/{conf}/volcoord/shifts/{shiftRef}/volunteers", func(w http.ResponseWriter, r *http.Request) {
		VolAdminShiftAddVolunteer(w, r, app)
	}).Methods("POST")

	r.HandleFunc("/{conf}/volcoord/shifts/{shiftRef}/volunteers/{volRef}/remove", func(w http.ResponseWriter, r *http.Request) {
		VolAdminShiftRemoveVolunteer(w, r, app)
	}).Methods("POST")

	r.HandleFunc("/{conf}/volcoord/vol/{volRef}", func(w http.ResponseWriter, r *http.Request) {
		VolAdminDetails(w, r, app)
	}).Methods("GET")

	r.HandleFunc("/{conf}/volcoord/vol/{volRef}/resend-signup", func(w http.ResponseWriter, r *http.Request) {
		VolAdminResendSignup(w, r, app)
	}).Methods("POST")

	r.HandleFunc("/{conf}/volcoord/vol/{volRef}/status", func(w http.ResponseWriter, r *http.Request) {
		VolAdminUpdateStatus(w, r, app)
	}).Methods("POST")

	r.HandleFunc("/{conf}/volcoord/vol/{volRef}/availability", func(w http.ResponseWriter, r *http.Request) {
		VolAdminUpdateAvailability(w, r, app)
	}).Methods("POST")

	r.HandleFunc("/{conf}/volcoord/vol/{volRef}/work-prefs", func(w http.ResponseWriter, r *http.Request) {
		VolAdminUpdateWorkPrefs(w, r, app)
	}).Methods("POST")

	r.HandleFunc("/{conf}/volcoord/vol/{volRef}/add-shift", func(w http.ResponseWriter, r *http.Request) {
		VolAdminAddShift(w, r, app)
	}).Methods("POST")

	r.HandleFunc("/{conf}/volcoord/vol/{volRef}/remove-shift", func(w http.ResponseWriter, r *http.Request) {
		VolAdminRemoveShift(w, r, app)
	}).Methods("POST")

	r.HandleFunc("/{conf}/volcoord/vol/{volRef}/scheduled", func(w http.ResponseWriter, r *http.Request) {
		VolAdminMarkScheduled(w, r, app)
	}).Methods("POST")

	r.HandleFunc("/{conf}/volcoord/email", func(w http.ResponseWriter, r *http.Request) {
		VolAdminBulkEmail(w, r, app)
	}).Methods("POST")

	r.HandleFunc("/{conf}/volcoord/decline-selected", func(w http.ResponseWriter, r *http.Request) {
		VolAdminDeclineSelected(w, r, app)
	}).Methods("POST")

	r.HandleFunc("/dashboard", func(w http.ResponseWriter, r *http.Request) {
		Dashboard(w, r, app)
	}).Methods("GET", "POST")
	for _, path := range []string{"/dashboard/events/{eventTag}", "/dashboard/events/{eventTag}/{eventSection}"} {
		r.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) { Dashboard(w, r, app) }).Methods("GET")
	}
	r.HandleFunc("/dashboard/hackathons", func(w http.ResponseWriter, r *http.Request) {
		DashboardHackathons(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/dashboard/orgs", func(w http.ResponseWriter, r *http.Request) {
		OrganizationDashboardIndex(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/dashboard/orgs/discover", func(w http.ResponseWriter, r *http.Request) {
		OrganizationDashboardDirectory(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/dashboard/orgs/invites/{inviteID}/accept", func(w http.ResponseWriter, r *http.Request) {
		OrganizationDashboardInviteAccept(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/dashboard/orgs/applications", func(w http.ResponseWriter, r *http.Request) {
		OrganizationApplicationCreate(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/dashboard/orgs/{organizationID}/membership-requests", func(w http.ResponseWriter, r *http.Request) {
		OrganizationMembershipRequestCreate(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/dashboard/orgs/{organizationID}/membership-policy", func(w http.ResponseWriter, r *http.Request) {
		OrganizationMembershipPolicyUpdate(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/dashboard/orgs/{organizationID}/membership-requests/{requestID}", func(w http.ResponseWriter, r *http.Request) {
		OrganizationMembershipRequestReview(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/dashboard/orgs/{organizationID}", func(w http.ResponseWriter, r *http.Request) {
		OrganizationDashboard(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/dashboard/orgs/{organizationID}/badges", func(w http.ResponseWriter, r *http.Request) {
		OrganizationDashboardBadges(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/dashboard/orgs/{organizationID}/people/search", func(w http.ResponseWriter, r *http.Request) {
		OrganizationDashboardPersonSearch(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/dashboard/orgs/{organizationID}/badge-grants", func(w http.ResponseWriter, r *http.Request) {
		OrganizationDashboardBadgeGrantCreate(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/dashboard/orgs/{organizationID}/badge-grants/{grantID}/cancel", func(w http.ResponseWriter, r *http.Request) {
		OrganizationDashboardBadgeGrantCancel(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/dashboard/orgs/{organizationID}/members", func(w http.ResponseWriter, r *http.Request) {
		OrganizationDashboardMemberAdd(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/dashboard/orgs/{organizationID}/profile", func(w http.ResponseWriter, r *http.Request) {
		OrganizationDashboardProfileUpdate(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/dashboard/orgs/{organizationID}/invites", func(w http.ResponseWriter, r *http.Request) {
		OrganizationDashboardInviteCreate(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/dashboard/orgs/{organizationID}/invites/{inviteID}/replace", func(w http.ResponseWriter, r *http.Request) {
		OrganizationDashboardInviteReplace(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/dashboard/orgs/{organizationID}/invites/{inviteID}/revoke", func(w http.ResponseWriter, r *http.Request) {
		OrganizationDashboardInviteRevoke(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/dashboard/orgs/{organizationID}/members/{personID}/role", func(w http.ResponseWriter, r *http.Request) {
		OrganizationDashboardMemberRoleUpdate(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/dashboard/orgs/{organizationID}/members/{personID}/remove", func(w http.ResponseWriter, r *http.Request) {
		OrganizationDashboardMemberRemove(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/dashboard/sponsor", func(w http.ResponseWriter, r *http.Request) {
		SponsorDashboardIndex(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/dashboard/sponsor/{organizationID}", func(w http.ResponseWriter, r *http.Request) {
		SponsorDashboard(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/dashboard/sponsor/{organizationID}/projects", func(w http.ResponseWriter, r *http.Request) {
		SponsorDashboardProjects(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/dashboard/sponsor/{organizationID}/hackathon-projects.csv", func(w http.ResponseWriter, r *http.Request) {
		SponsorDashboardHackathonCSV(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/dashboard/sponsor/{organizationID}/profile", func(w http.ResponseWriter, r *http.Request) {
		SponsorDashboardProfileUpdate(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/dashboard/sponsor/{organizationID}/invites", func(w http.ResponseWriter, r *http.Request) {
		SponsorDashboardInviteCreate(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/dashboard/sponsor/{organizationID}/members/{personID}/remove", func(w http.ResponseWriter, r *http.Request) {
		SponsorDashboardMemberRemove(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/dashboard/sponsor/{organizationID}/prize-proposals", func(w http.ResponseWriter, r *http.Request) {
		SponsorDashboardPrizeProposalCreate(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/dashboard/sponsor/{organizationID}/prize-proposals/{proposalID}", func(w http.ResponseWriter, r *http.Request) {
		SponsorDashboardPrizeProposalUpdate(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/dashboard/sponsor/{organizationID}/tickets", func(w http.ResponseWriter, r *http.Request) {
		SponsorDashboardTicketsIssue(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/dashboard/sponsor/{organizationID}/payouts/{distributionID}/paid", func(w http.ResponseWriter, r *http.Request) {
		SponsorDashboardPayoutPaid(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/sponsor-invites/{token}", func(w http.ResponseWriter, r *http.Request) {
		SponsorInvite(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/sponsor-invites/{token}", func(w http.ResponseWriter, r *http.Request) {
		SponsorInviteAccept(w, r, app)
	}).Methods("POST")

	r.HandleFunc("/login", func(w http.ResponseWriter, r *http.Request) {
		Login(w, r, app)
	}).Methods("GET", "POST")
	r.HandleFunc("/reauth", func(w http.ResponseWriter, r *http.Request) {
		Reauthenticate(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) {
		OAuthServerMetadata(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/oauth/authorize", func(w http.ResponseWriter, r *http.Request) {
		OAuthAuthorize(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/oauth/authorize", func(w http.ResponseWriter, r *http.Request) {
		OAuthAuthorizeDecision(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/oauth/token", func(w http.ResponseWriter, r *http.Request) {
		OAuthToken(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/oauth/token", func(w http.ResponseWriter, r *http.Request) {
		OAuthTokenPreflight(w, r, app)
	}).Methods("OPTIONS")
	r.HandleFunc("/oauth/revoke", func(w http.ResponseWriter, r *http.Request) {
		OAuthRevoke(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/oauth/revoke", func(w http.ResponseWriter, r *http.Request) {
		OAuthTokenPreflight(w, r, app)
	}).Methods("OPTIONS")
	r.HandleFunc("/signer/vaults", func(w http.ResponseWriter, r *http.Request) {
		ManagedSignerVaults(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/signer/authorize", func(w http.ResponseWriter, r *http.Request) {
		ManagedSignerAuthorize(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/signer/authorize", func(w http.ResponseWriter, r *http.Request) {
		ManagedSignerAuthorizeDecision(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/signer/authorize/resume", func(w http.ResponseWriter, r *http.Request) {
		ManagedSignerAuthorizeResume(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/change-temporary-password", func(w http.ResponseWriter, r *http.Request) { ChangeTemporaryPassword(w, r, app) }).Methods("GET", "POST")
	r.HandleFunc("/admin/people/temporary-password", func(w http.ResponseWriter, r *http.Request) { AdminTemporaryPassword(w, r, app) }).Methods("GET", "POST")
	r.HandleFunc("/login/password", func(w http.ResponseWriter, r *http.Request) {
		PasswordLogin(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/auth/passkey/login/challenge", func(w http.ResponseWriter, r *http.Request) {
		PasskeyLoginChallenge(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/auth/passkey/login/verify", func(w http.ResponseWriter, r *http.Request) {
		PasskeyLoginVerify(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/auth/passkey/register/challenge", func(w http.ResponseWriter, r *http.Request) {
		PasskeyRegisterChallenge(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/auth/passkey/register/verify", func(w http.ResponseWriter, r *http.Request) {
		PasskeyRegisterVerify(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/auth/passkey/unlink", func(w http.ResponseWriter, r *http.Request) {
		PasskeyUnlink(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/forgot-password", func(w http.ResponseWriter, r *http.Request) {
		ForgotPassword(w, r, app)
	}).Methods("GET", "POST")
	r.HandleFunc("/reset-password", func(w http.ResponseWriter, r *http.Request) {
		ResetPassword(w, r, app)
	}).Methods("GET", "POST")
	r.HandleFunc("/auth/oauth/{provider:github|discord|gitlab|mlh}", func(w http.ResponseWriter, r *http.Request) {
		OAuthStart(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/auth/oauth/{provider:github|discord|gitlab|mlh}/callback", func(w http.ResponseWriter, r *http.Request) {
		OAuthCallback(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/auth/oauth/{provider:github|discord|gitlab|mlh}/email", func(w http.ResponseWriter, r *http.Request) {
		OAuthEmailLink(w, r, app)
	}).Methods("GET", "POST")
	r.HandleFunc("/auth/oauth/{provider:github|discord|gitlab|mlh}/confirm", func(w http.ResponseWriter, r *http.Request) {
		OAuthConfirm(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/auth/oauth/{provider:github|discord|gitlab|mlh}/confirm", func(w http.ResponseWriter, r *http.Request) {
		OAuthConfirmAccept(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/auth/oauth/{provider:github|discord|gitlab|mlh}/unlink", func(w http.ResponseWriter, r *http.Request) {
		OAuthUnlink(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/auth/nostr/challenge", func(w http.ResponseWriter, r *http.Request) {
		NostrChallenge(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/auth/nostr/verify", func(w http.ResponseWriter, r *http.Request) {
		NostrVerify(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/auth/nostr/link/challenge", func(w http.ResponseWriter, r *http.Request) {
		NostrLinkChallenge(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/auth/nostr/link/verify", func(w http.ResponseWriter, r *http.Request) {
		NostrLinkVerify(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/auth/nostr/unlink", func(w http.ResponseWriter, r *http.Request) {
		NostrUnlink(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/auth", func(w http.ResponseWriter, r *http.Request) {
		AuthLanding(w, r, app)
	}).Methods("GET", "POST")
	r.HandleFunc("/auth/resend", func(w http.ResponseWriter, r *http.Request) {
		MagicLinkResend(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/account/merge/confirm", func(w http.ResponseWriter, r *http.Request) {
		PersonMergeConfirmation(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/account/merge/confirm", func(w http.ResponseWriter, r *http.Request) {
		PersonMergeConfirmationAccept(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/logout", func(w http.ResponseWriter, r *http.Request) {
		LogoutHandler(w, r, app)
	}).Methods("POST")

	// /dashboard/affiliate/* MUST be registered before
	// /dashboard/{confTag}/edit below, otherwise mux's first-match
	// rule has /dashboard/affiliate/edit eaten by the speakerconf
	// route (confTag="affiliate" → DashboardEditSpeakerConf can't
	// find the conf, silently bounces the visitor back to
	// /dashboard with no flash).
	r.HandleFunc("/dashboard/affiliate", func(w http.ResponseWriter, r *http.Request) {
		AffiliateLanding(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/dashboard/affiliate/new", func(w http.ResponseWriter, r *http.Request) {
		AffiliateNew(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/dashboard/affiliate/new", func(w http.ResponseWriter, r *http.Request) {
		AffiliateCreate(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/dashboard/affiliate/edit", func(w http.ResponseWriter, r *http.Request) {
		AffiliateEdit(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/dashboard/affiliate/edit", func(w http.ResponseWriter, r *http.Request) {
		AffiliateUpdate(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/dashboard/affiliate/disable", func(w http.ResponseWriter, r *http.Request) {
		AffiliateDisable(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/dashboard/hackathon-ticket-entitlements/{entitlementID}/claim", func(w http.ResponseWriter, r *http.Request) {
		DashboardClaimHackathonTicket(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/dashboard/tickets", func(w http.ResponseWriter, r *http.Request) {
		DashboardHackathonTickets(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/dashboard/orders", func(w http.ResponseWriter, r *http.Request) {
		DashboardOrders(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/dashboard/pos-purchases/{sale}", func(w http.ResponseWriter, r *http.Request) { DashboardPOSReceipt(w, r, app) }).Methods("GET")
	r.HandleFunc("/dashboard/orders/{order}", func(w http.ResponseWriter, r *http.Request) {
		DashboardOrder(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/dashboard/orders/{order}/invoice", func(w http.ResponseWriter, r *http.Request) { DashboardPurchaseInvoice(w, r, app) }).Methods("GET", "POST")
	r.HandleFunc("/dashboard/orders/{order}/receipt", func(w http.ResponseWriter, r *http.Request) {
		DashboardOrderReceipt(w, r, app)
	}).Methods("GET")

	r.HandleFunc("/dashboard/{confTag}/edit", func(w http.ResponseWriter, r *http.Request) {
		DashboardEditSpeakerConf(w, r, app)
	}).Methods("GET", "POST")

	r.HandleFunc("/api/orgs/search", func(w http.ResponseWriter, r *http.Request) {
		OrgSearch(w, r, app)
	}).Methods("GET")

	r.HandleFunc("/api/speakers/search", func(w http.ResponseWriter, r *http.Request) {
		SpeakerSearch(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/api/people/search", func(w http.ResponseWriter, r *http.Request) {
		PersonSearch(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/api/speakers/{speakerID}/roles", func(w http.ResponseWriter, r *http.Request) {
		SpeakerRolesGet(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/admin", func(w http.ResponseWriter, r *http.Request) {
		GlobalAdminDashboard(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/admin/reports/annual", func(w http.ResponseWriter, r *http.Request) {
		AdminAnnualSponsorReport(w, r, app)
	}).Methods("GET", "POST")
	r.HandleFunc("/admin/reports/preview", func(w http.ResponseWriter, r *http.Request) {
		AdminSponsorReportPreview(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/admin/report", func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		query.Set("event", mux.Vars(r)["conf"])
		r.URL.RawQuery = query.Encode()
		AdminSponsorReport(w, r, app)
	}).Methods("GET", "POST")
	r.HandleFunc("/admin/antarctica/preview", func(w http.ResponseWriter, r *http.Request) {
		AdminAntarcticaPreview(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/admin/reports", func(w http.ResponseWriter, r *http.Request) {
		AdminSponsorReport(w, r, app)
	}).Methods("GET", "POST")
	r.HandleFunc("/admin/roles", func(w http.ResponseWriter, r *http.Request) {
		SpeakerRolesUpdate(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/subscribers", func(w http.ResponseWriter, r *http.Request) {
		AdminSubscribers(w, r, app)
	}).Methods("GET")
	registerEventWizard(r, app)
	registerOrganizationShops(r, app)
	r.HandleFunc("/admin/discounts", func(w http.ResponseWriter, r *http.Request) {
		GlobalAdminDiscounts(w, r, app)
	}).Methods("GET", "POST")
	r.HandleFunc("/admin/people/delete", func(w http.ResponseWriter, r *http.Request) {
		AdminPersonDelete(w, r, app)
	}).Methods("GET", "POST")
	r.HandleFunc("/admin/people", func(w http.ResponseWriter, r *http.Request) {
		AdminPeople(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/admin/people/merge", func(w http.ResponseWriter, r *http.Request) {
		AdminPersonMerge(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/admin/people/merge", func(w http.ResponseWriter, r *http.Request) {
		AdminPersonMergeSave(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/people/merges/{mergeID}", func(w http.ResponseWriter, r *http.Request) {
		AdminPersonMergeAudit(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/admin/people/merges/{mergeID}/undo", func(w http.ResponseWriter, r *http.Request) {
		AdminPersonMergeUndo(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/homepage-speakers", func(w http.ResponseWriter, r *http.Request) {
		GlobalAdminHomepageSpeakersUpdate(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/hackathons", func(w http.ResponseWriter, r *http.Request) {
		HackathonAdminList(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/admin/hackathons/new", func(w http.ResponseWriter, r *http.Request) {
		HackathonAdminNew(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/admin/hackathons", func(w http.ResponseWriter, r *http.Request) {
		HackathonAdminCreate(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/hackathons/{competitionID}", func(w http.ResponseWriter, r *http.Request) {
		HackathonAdminEdit(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/admin/hackathons/{competitionID}/projects", func(w http.ResponseWriter, r *http.Request) {
		HackathonAdminProjects(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/admin/hackathons/{competitionID}/projects", func(w http.ResponseWriter, r *http.Request) {
		HackathonAdminCreateProject(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/hackathons/{competitionID}/projects/assign-numbers", func(w http.ResponseWriter, r *http.Request) {
		HackathonAdminAssignProjectNumbers(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/hackathons/{competitionID}/projects/{projectID}", func(w http.ResponseWriter, r *http.Request) {
		HackathonAdminUpdateProject(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/hackathons/{competitionID}/projects/{projectID}/members", func(w http.ResponseWriter, r *http.Request) {
		HackathonAdminAddProjectMember(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/hackathons/{competitionID}/projects/{projectID}/delete", func(w http.ResponseWriter, r *http.Request) {
		HackathonAdminDeleteProject(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/hackathons/{competitionID}/timeline", func(w http.ResponseWriter, r *http.Request) {
		HackathonAdminTimeline(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/admin/hackathons/{competitionID}/timeline", func(w http.ResponseWriter, r *http.Request) {
		HackathonAdminUpdateTimeline(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/hackathons/{competitionID}/people/search", func(w http.ResponseWriter, r *http.Request) {
		HackathonAdminPersonSearch(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/admin/hackathons/{competitionID}/managers", func(w http.ResponseWriter, r *http.Request) {
		HackathonAdminManagers(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/admin/hackathons/{competitionID}/managers", func(w http.ResponseWriter, r *http.Request) {
		HackathonAdminAddManager(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/hackathons/{competitionID}/managers/scope", func(w http.ResponseWriter, r *http.Request) {
		HackathonAdminUpdateManagerScope(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/hackathons/{competitionID}/managers/remove", func(w http.ResponseWriter, r *http.Request) {
		HackathonAdminRemoveManager(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/hackathons/{competitionID}/judging", func(w http.ResponseWriter, r *http.Request) {
		HackathonAdminJudging(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/admin/hackathons/{competitionID}/judging/print", func(w http.ResponseWriter, r *http.Request) {
		HackathonAdminJudgingSheet(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/admin/hackathons/{competitionID}/judging/mode", func(w http.ResponseWriter, r *http.Request) {
		HackathonAdminUpdateJudgingMode(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/hackathons/{competitionID}/judging/scores", func(w http.ResponseWriter, r *http.Request) {
		HackathonAdminScoreReview(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/admin/hackathons/{competitionID}/judging/deliberation", func(w http.ResponseWriter, r *http.Request) {
		HackathonAdminSaveDeliberation(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/hackathons/{competitionID}/judging/advance", func(w http.ResponseWriter, r *http.Request) {
		HackathonAdminAdvanceProjects(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/hackathons/{competitionID}/judging/scores/remove-ballot", func(w http.ResponseWriter, r *http.Request) {
		HackathonAdminRemoveJudgeBallot(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/hackathons/{competitionID}/judging/events", func(w http.ResponseWriter, r *http.Request) {
		HackathonAdminCreateJudgeEvent(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/hackathons/{competitionID}/judging/events/ranks", func(w http.ResponseWriter, r *http.Request) {
		HackathonAdminUpdateJudgeEventRanks(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/hackathons/{competitionID}/judging/events/state", func(w http.ResponseWriter, r *http.Request) {
		HackathonAdminUpdateJudgeEventState(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/hackathons/{competitionID}/judging/events/delete", func(w http.ResponseWriter, r *http.Request) {
		HackathonAdminDeleteJudgeEvent(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/hackathons/{competitionID}/judging/judges", func(w http.ResponseWriter, r *http.Request) {
		HackathonAdminAddJudge(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/hackathons/{competitionID}/judging/judges/roles", func(w http.ResponseWriter, r *http.Request) {
		HackathonAdminUpdateJudgeRoles(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/hackathons/{competitionID}/judging/judges/order", func(w http.ResponseWriter, r *http.Request) {
		HackathonAdminUpdateJudgeOrder(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/hackathons/{competitionID}/judging/judges/invites", func(w http.ResponseWriter, r *http.Request) {
		HackathonAdminCreateJudgeInvite(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/hackathons/{competitionID}/judging/judges/remove", func(w http.ResponseWriter, r *http.Request) {
		HackathonAdminRemoveJudge(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/hackathons/{competitionID}/awards", func(w http.ResponseWriter, r *http.Request) {
		HackathonAdminAwards(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/admin/hackathons/{competitionID}/awards", func(w http.ResponseWriter, r *http.Request) {
		HackathonAdminCreateAward(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/hackathons/{competitionID}/awards/update", func(w http.ResponseWriter, r *http.Request) {
		HackathonAdminUpdateAward(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/hackathons/{competitionID}/awards/archive", func(w http.ResponseWriter, r *http.Request) {
		HackathonAdminArchiveAward(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/hackathons/{competitionID}/awards/restore", func(w http.ResponseWriter, r *http.Request) {
		HackathonAdminRestoreAward(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/hackathons/{competitionID}/awards/delete", func(w http.ResponseWriter, r *http.Request) {
		HackathonAdminDeleteArchivedAward(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/hackathons/{competitionID}/awards/prizes", func(w http.ResponseWriter, r *http.Request) {
		HackathonAdminCreatePrize(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/hackathons/{competitionID}/awards/prizes/update", func(w http.ResponseWriter, r *http.Request) {
		HackathonAdminUpdatePrize(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/hackathons/{competitionID}/awards/prizes/delete", func(w http.ResponseWriter, r *http.Request) {
		HackathonAdminDeletePrize(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/hackathons/{competitionID}/awards/assign", func(w http.ResponseWriter, r *http.Request) {
		HackathonAdminAssignAward(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/hackathons/{competitionID}/awards/remove", func(w http.ResponseWriter, r *http.Request) {
		HackathonAdminRemoveAward(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/hackathons/{competitionID}/results/finalize", func(w http.ResponseWriter, r *http.Request) {
		HackathonAdminFinalizeResults(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/hackathons/{competitionID}/results/reopen", func(w http.ResponseWriter, r *http.Request) {
		HackathonAdminReopenResults(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/hackathons/{competitionID}/awards/judges", func(w http.ResponseWriter, r *http.Request) {
		HackathonAdminAddAwardJudge(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/hackathons/{competitionID}/awards/judges/remove", func(w http.ResponseWriter, r *http.Request) {
		HackathonAdminRemoveAwardJudge(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/hackathons/{competitionID}/visibility", func(w http.ResponseWriter, r *http.Request) {
		HackathonAdminUpdateVisibility(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/hackathons/{competitionID}", func(w http.ResponseWriter, r *http.Request) {
		HackathonAdminUpdate(w, r, app)
	}).Methods("POST")
	registerConferenceHackathonAdminRoutes(r, app)
	registerPOSRoutes(r, app)
	registerPrizePoolRoutes(r, app)
	r.HandleFunc("/admin/easyship", func(w http.ResponseWriter, r *http.Request) {
		AdminEasyship(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/admin/easyship", func(w http.ResponseWriter, r *http.Request) {
		AdminEasyshipSave(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/missives", func(w http.ResponseWriter, r *http.Request) {
		TemplatedMissivesAdmin(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/admin/missives/new", func(w http.ResponseWriter, r *http.Request) {
		TemplatedMissivesNew(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/admin/missives/{uid:[0-9]+}", func(w http.ResponseWriter, r *http.Request) {
		TemplatedMissivesEdit(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/admin/missives/{uid:[0-9]+}/inline", func(w http.ResponseWriter, r *http.Request) {
		InlineMissiveSave(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/missives/{uid:[0-9]+}/conference-template", func(w http.ResponseWriter, r *http.Request) {
		GlobalConferenceCampaignTemplateSave(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/missives/{uid:[0-9]+}/delete", func(w http.ResponseWriter, r *http.Request) {
		TemplatedMissivesDelete(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/missives/{uid:[0-9]+}/cancel", func(w http.ResponseWriter, r *http.Request) {
		TemplatedMissivesCancel(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/missives", func(w http.ResponseWriter, r *http.Request) {
		TemplatedMissivesSave(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/missives/weekly", func(w http.ResponseWriter, r *http.Request) {
		TemplatedMissivesCreateWeekly(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/missives/weekly/test-auto-draft", func(w http.ResponseWriter, r *http.Request) {
		TemplatedMissivesTestWeeklyAutomation(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/missives/upload-image", func(w http.ResponseWriter, r *http.Request) {
		TemplatedMissivesUploadImage(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/missives/test-send", func(w http.ResponseWriter, r *http.Request) {
		TemplatedMissivesTestSend(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/missives/schedule", func(w http.ResponseWriter, r *http.Request) {
		TemplatedMissivesSchedule(w, r, app)
	}).Methods("POST")

	r.HandleFunc("/{conf}/hackathon", func(w http.ResponseWriter, r *http.Request) {
		HackathonShow(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/{conf}/hackathon/awards/{awardSlug}", func(w http.ResponseWriter, r *http.Request) {
		HackathonShow(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/{conf}/hackathon/schedule", func(w http.ResponseWriter, r *http.Request) {
		HackathonSchedule(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/{conf}/hackathon/schedule/{segmentID}/calendar.ics", func(w http.ResponseWriter, r *http.Request) {
		HackathonScheduleICS(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/{conf}/hackathon/judging", func(w http.ResponseWriter, r *http.Request) {
		HackathonJudging(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/{conf}/hackathon/judging/submitted", func(w http.ResponseWriter, r *http.Request) {
		HackathonBallotSubmitted(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/{conf}/hackathon/judging/results/live", func(w http.ResponseWriter, r *http.Request) {
		HackathonJudgingLiveResults(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/{conf}/hackathon/judging/scorecards", func(w http.ResponseWriter, r *http.Request) {
		HackathonScorecardSubmit(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/hackathon/judging/award-winners", func(w http.ResponseWriter, r *http.Request) {
		HackathonAwardWinnerAssign(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/hackathon/judging/award-winners/remove", func(w http.ResponseWriter, r *http.Request) {
		HackathonAwardWinnerRemove(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/hackathon/projects/new", func(w http.ResponseWriter, r *http.Request) {
		HackathonProjectNew(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/{conf}/hackathon/projects", func(w http.ResponseWriter, r *http.Request) {
		target := "/" + url.PathEscape(mux.Vars(r)["conf"]) + "/hackathon#projects"
		http.Redirect(w, r, target, http.StatusSeeOther)
	}).Methods("GET", "HEAD")
	r.HandleFunc("/{conf}/hackathon/projects", func(w http.ResponseWriter, r *http.Request) {
		HackathonProjectCreate(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/hackathons/invites/{token}", func(w http.ResponseWriter, r *http.Request) {
		HackathonProjectInviteAccept(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/hackathons/judge-invites/{token}", func(w http.ResponseWriter, r *http.Request) {
		HackathonJudgeInviteAccept(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/{conf}/hackathon/projects/{projectID}/invites", func(w http.ResponseWriter, r *http.Request) {
		HackathonProjectInviteCreate(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/hackathon/projects/{projectID}/team/remove", func(w http.ResponseWriter, r *http.Request) {
		HackathonProjectMemberRemove(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/hackathon/projects/{projectID}/submit", func(w http.ResponseWriter, r *http.Request) {
		HackathonProjectSubmit(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/hackathon/projects/{projectID}/sponsor-contact-consent", func(w http.ResponseWriter, r *http.Request) {
		HackathonSponsorContactConsentUpdate(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/hackathon/projects/{projectID}/delete", func(w http.ResponseWriter, r *http.Request) {
		HackathonProjectDelete(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/hackathon/projects/{projectID}/edit", func(w http.ResponseWriter, r *http.Request) {
		HackathonProjectEdit(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/{conf}/hackathon/projects/{projectID}/edit", func(w http.ResponseWriter, r *http.Request) {
		HackathonProjectUpdate(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/hackathon/projects/{projectID}", func(w http.ResponseWriter, r *http.Request) {
		HackathonProjectShow(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/admin/merch", func(w http.ResponseWriter, r *http.Request) {
		AdminMerch(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/admin/merch", func(w http.ResponseWriter, r *http.Request) {
		AdminMerchCreate(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/merch/new", func(w http.ResponseWriter, r *http.Request) {
		AdminMerchNew(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/admin/merch/orders", func(w http.ResponseWriter, r *http.Request) {
		AdminMerchOrders(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/admin/service-closure", func(w http.ResponseWriter, r *http.Request) { AdminServiceClosure(w, r, app) }).Methods("GET", "POST")
	r.HandleFunc("/admin/service-refunds", func(w http.ResponseWriter, r *http.Request) {
		AdminServiceRefunds(w, r, app)
	}).Methods("GET", "POST")
	r.HandleFunc("/admin/service-payments", func(w http.ResponseWriter, r *http.Request) {
		AdminServicePayments(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/admin/merch/orders/{order}", func(w http.ResponseWriter, r *http.Request) {
		AdminMerchOrder(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/admin/merch/orders/{order}/{action}", func(w http.ResponseWriter, r *http.Request) {
		AdminMerchOrderAction(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/merch/{id}", func(w http.ResponseWriter, r *http.Request) {
		AdminMerchProduct(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/admin/merch/{id}", func(w http.ResponseWriter, r *http.Request) {
		AdminMerchUpdate(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/merch/{id}/upload-image", func(w http.ResponseWriter, r *http.Request) {
		AdminMerchUploadImage(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/merch/{id}/variants", func(w http.ResponseWriter, r *http.Request) {
		AdminMerchVariantCreate(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/merch/{id}/variants/{variant}", func(w http.ResponseWriter, r *http.Request) {
		AdminMerchVariantUpdate(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/merch/{id}/images/{image}", func(w http.ResponseWriter, r *http.Request) {
		AdminMerchImageUpdate(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/merch/{id}/images/{image}/social-card", func(w http.ResponseWriter, r *http.Request) {
		AdminMerchImageSocialCard(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/merch/{id}/options", func(w http.ResponseWriter, r *http.Request) {
		AdminMerchOptionSave(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/merch/{id}/options/{option}", func(w http.ResponseWriter, r *http.Request) {
		AdminMerchOptionSave(w, r, app)
	}).Methods("POST")

	r.HandleFunc("/shop", func(w http.ResponseWriter, r *http.Request) {
		ShopHome(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/shop/all", func(w http.ResponseWriter, r *http.Request) {
		ShopCollection(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/shop/cart", func(w http.ResponseWriter, r *http.Request) {
		ShopCart(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/shop/cart/add", func(w http.ResponseWriter, r *http.Request) {
		ShopCartAdd(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/shop/cart", func(w http.ResponseWriter, r *http.Request) {
		ShopCartUpdate(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/shop/checkout", func(w http.ResponseWriter, r *http.Request) {
		ShopCheckout(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/shop/checkout", func(w http.ResponseWriter, r *http.Request) {
		ShopCheckoutCreate(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/shop/shipping-rates", func(w http.ResponseWriter, r *http.Request) {
		ShopShippingRates(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/shop/tax-quote", func(w http.ResponseWriter, r *http.Request) {
		ShopTaxQuote(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/shop/checkout/cancel/{order}", func(w http.ResponseWriter, r *http.Request) {
		ShopCheckoutCancel(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/shop/success/{order}", func(w http.ResponseWriter, r *http.Request) {
		ShopSuccess(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/shop/{slug}", func(w http.ResponseWriter, r *http.Request) {
		ShopItem(w, r, app)
	}).Methods("GET")

	r.HandleFunc("/dashboard/talks/{proposalID}/edit", func(w http.ResponseWriter, r *http.Request) {
		DashboardEditProposal(w, r, app)
	}).Methods("GET", "POST")

	r.HandleFunc("/dashboard/talks/{proposalID}/details", func(w http.ResponseWriter, r *http.Request) {
		DashboardTalkDetails(w, r, app)
	}).Methods("GET")

	r.HandleFunc("/dashboard/talks/{proposalID}/resources", func(w http.ResponseWriter, r *http.Request) {
		DashboardTalkResources(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/dashboard/conftalks/{confTalkID}/resources", func(w http.ResponseWriter, r *http.Request) {
		DashboardConfTalkResources(w, r, app)
	}).Methods("POST")

	r.HandleFunc("/dashboard/talks/{proposalID}/withdraw", func(w http.ResponseWriter, r *http.Request) {
		DashboardWithdraw(w, r, app)
	}).Methods("POST")

	r.HandleFunc("/dashboard/talks/{proposalID}/accept", func(w http.ResponseWriter, r *http.Request) {
		DashboardAcceptInvite(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/dashboard/talks/{proposalID}/decline", func(w http.ResponseWriter, r *http.Request) {
		DashboardDeclineInvite(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/dashboard/talks/{proposalID}/confirm", func(w http.ResponseWriter, r *http.Request) {
		DashboardConfirmTalk(w, r, app)
	}).Methods("GET")

	r.HandleFunc("/dashboard/invite/{proposalID}", func(w http.ResponseWriter, r *http.Request) {
		DashboardInviteCoSpeaker(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/dashboard/talks/{proposalID}/speakers/{speakerConfID}/remove", func(w http.ResponseWriter, r *http.Request) {
		DashboardRemoveCoSpeaker(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/dashboard/profile", func(w http.ResponseWriter, r *http.Request) {
		DashboardEditSpeaker(w, r, app)
	}).Methods("GET", "POST")
	r.HandleFunc("/dashboard/profile/keys", func(w http.ResponseWriter, r *http.Request) {
		DashboardProfilePGPKeys(w, r, app)
	}).Methods("GET", "POST")
	r.HandleFunc("/dashboard/profile/badges", func(w http.ResponseWriter, r *http.Request) {
		DashboardProfileBadges(w, r, app)
	}).Methods("GET", "POST")
	r.HandleFunc("/dashboard/speaker", func(w http.ResponseWriter, r *http.Request) {
		target := "/dashboard/profile"
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, target, http.StatusPermanentRedirect)
	}).Methods("GET", "POST")
	r.HandleFunc("/dashboard/emails", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/dashboard/settings", http.StatusMovedPermanently)
	}).Methods("GET")
	r.HandleFunc("/dashboard/settings", func(w http.ResponseWriter, r *http.Request) {
		DashboardPersonEmails(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/dashboard/subscriptions", func(w http.ResponseWriter, r *http.Request) {
		DashboardSubscriptions(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/dashboard/insider", func(w http.ResponseWriter, r *http.Request) {
		DashboardInsiderPreferences(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/dashboard/settings/api-tokens", func(w http.ResponseWriter, r *http.Request) {
		DashboardAPITokenCreate(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/dashboard/settings/api-tokens/sponsor-billing", func(w http.ResponseWriter, r *http.Request) {
		DashboardAPITokenEnableSponsorBilling(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/dashboard/settings/api-tokens/revoke", func(w http.ResponseWriter, r *http.Request) {
		DashboardAPITokenRevoke(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/antarctica", func(w http.ResponseWriter, r *http.Request) { AdminAntarctica(w, r, app) }).Methods("GET", "POST")
	r.HandleFunc("/admin/site-features", func(w http.ResponseWriter, r *http.Request) { AdminSiteFeatures(w, r, app) }).Methods("GET", "POST")
	r.HandleFunc("/dashboard/settings/oauth-clients", func(w http.ResponseWriter, r *http.Request) {
		DashboardOAuthClientCreate(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/dashboard/settings/oauth-consents/revoke", func(w http.ResponseWriter, r *http.Request) {
		DashboardOAuthConsentRevoke(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/dashboard/settings/oauth-clients/permissions", func(w http.ResponseWriter, r *http.Request) {
		DashboardOAuthClientPermissions(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/dashboard/settings/oauth-clients/revoke", func(w http.ResponseWriter, r *http.Request) {
		DashboardOAuthClientRevoke(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/dashboard/emails/request", func(w http.ResponseWriter, r *http.Request) {
		DashboardPersonEmailRequest(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/dashboard/emails/resend", func(w http.ResponseWriter, r *http.Request) {
		DashboardPersonEmailResend(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/dashboard/emails/verify", func(w http.ResponseWriter, r *http.Request) {
		DashboardPersonEmailVerify(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/dashboard/emails/verify", func(w http.ResponseWriter, r *http.Request) {
		DashboardPersonEmailVerifyConfirm(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/dashboard/emails/primary", func(w http.ResponseWriter, r *http.Request) {
		DashboardPersonEmailPrimary(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/dashboard/emails/remove", func(w http.ResponseWriter, r *http.Request) {
		DashboardPersonEmailRemove(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/dashboard/password", func(w http.ResponseWriter, r *http.Request) {
		DashboardPasswordSet(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/dashboard/satellites/{eventID}/edit", func(w http.ResponseWriter, r *http.Request) {
		DashboardSatelliteEventEdit(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/dashboard/satellites/{eventID}/edit", func(w http.ResponseWriter, r *http.Request) {
		DashboardSatelliteEventSave(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/dashboard/satellites/{eventID}/upload-img", func(w http.ResponseWriter, r *http.Request) {
		DashboardSatelliteEventImageUpload(w, r, app)
	}).Methods("POST")

	r.HandleFunc("/invite-speaker/{proposalID}", func(w http.ResponseWriter, r *http.Request) {
		InviteSpeaker(w, r, app)
	}).Methods("GET", "POST")
	r.HandleFunc("/invite-speaker/{proposalID}/decline", func(w http.ResponseWriter, r *http.Request) {
		InviteSpeakerDecline(w, r, app)
	}).Methods("POST")

	// Backwards compat: retire the old volunteer-only email form in favor of
	// the unified login page while preserving its intended destination.
	r.HandleFunc("/volunteers/findshift", func(w http.ResponseWriter, r *http.Request) {
		redirectVolunteerFindShiftLogin(w, r)
	}).Methods("GET", "POST")

	// Backwards compat: existing magic-link emails point at /vols/shift.
	// Forward them to /dashboard, preserving the HMAC + email query params.
	r.HandleFunc("/vols/shift", func(w http.ResponseWriter, r *http.Request) {
		target := "/dashboard"
		if raw := r.URL.RawQuery; raw != "" {
			target += "?" + raw
		}
		http.Redirect(w, r, target, http.StatusFound)
	}).Methods("GET", "POST")

	r.HandleFunc("/dashboard/vol/{shiftRef}/calendar.ics", func(w http.ResponseWriter, r *http.Request) {
		DashboardVolShiftICS(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/dashboard/vol/{conf}/shifts/resend-invites", func(w http.ResponseWriter, r *http.Request) {
		DashboardVolShiftsResend(w, r, app)
	}).Methods("POST")

	r.HandleFunc("/vols/shift/{conf}", func(w http.ResponseWriter, r *http.Request) {
		VolunteerShiftSignup(w, r, app)
	}).Methods("GET")

	r.HandleFunc("/vols/shift/{conf}/select", func(w http.ResponseWriter, r *http.Request) {
		VolunteerSelectShift(w, r, app)
	}).Methods("POST")

	r.HandleFunc("/vols/shift/{conf}/remove", func(w http.ResponseWriter, r *http.Request) {
		VolunteerRemoveShift(w, r, app)
	}).Methods("POST")

	r.HandleFunc("/vols/shift/{conf}/submit", func(w http.ResponseWriter, r *http.Request) {
		VolunteerSubmitShifts(w, r, app)
	}).Methods("POST")

	r.HandleFunc("/vols/shift/{conf}/decline", func(w http.ResponseWriter, r *http.Request) {
		VolunteerDecline(w, r, app)
	}).Methods("POST")

	r.HandleFunc("/vols/shift/{conf}/availability", func(w http.ResponseWriter, r *http.Request) {
		VolunteerUpdateAvailability(w, r, app)
	}).Methods("POST")

	r.HandleFunc("/vols/shift/{conf}/work-prefs", func(w http.ResponseWriter, r *http.Request) {
		VolunteerUpdateWorkPrefs(w, r, app)
	}).Methods("POST")

	r.HandleFunc("/{conf}/admin/gifts", func(w http.ResponseWriter, r *http.Request) {
		AdminGifts(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/{conf}/admin/gifts/clipart.zip", func(w http.ResponseWriter, r *http.Request) {
		AdminGiftsClipartZip(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/{conf}/admin/comp-tickets", func(w http.ResponseWriter, r *http.Request) {
		AdminCompTickets(w, r, app)
	}).Methods("GET", "POST")
	r.HandleFunc("/{conf}/admin/discounts", func(w http.ResponseWriter, r *http.Request) {
		AdminDiscounts(w, r, app)
	}).Methods("GET", "POST")
	r.HandleFunc("/{conf}/admin/recordings", func(w http.ResponseWriter, r *http.Request) {
		RecordingsAdminList(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/{conf}/admin/recordings/oauth/youtube/start", func(w http.ResponseWriter, r *http.Request) {
		RecordingsYTOAuthStart(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/admin/recordings/oauth/youtube/callback", func(w http.ResponseWriter, r *http.Request) {
		RecordingsYTOAuthCallback(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/{conf}/admin/recordings/oauth/youtube/callback", func(w http.ResponseWriter, r *http.Request) {
		RecordingsYTOAuthCallback(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/{conf}/admin/recordings/oauth/youtube/disconnect", func(w http.ResponseWriter, r *http.Request) {
		RecordingsYTOAuthDisconnect(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/admin/recordings/autoschedule", func(w http.ResponseWriter, r *http.Request) {
		RecordingsAdminAutoschedulePreview(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/{conf}/admin/recordings/autoschedule", func(w http.ResponseWriter, r *http.Request) {
		RecordingsAdminAutoscheduleApply(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/admin/recordings/notify-speakers", func(w http.ResponseWriter, r *http.Request) {
		RecordingsAdminNotifySpeakersPreview(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/{conf}/admin/recordings/notify-speakers", func(w http.ResponseWriter, r *http.Request) {
		RecordingsAdminNotifySpeakersApply(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/admin/recordings/notify-speakers/test", func(w http.ResponseWriter, r *http.Request) {
		RecordingsAdminNotifySpeakersTest(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/admin/recordings/upload-youtube", func(w http.ResponseWriter, r *http.Request) {
		RecordingsAdminBulkUploadYTPreview(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/{conf}/admin/recordings/upload-youtube", func(w http.ResponseWriter, r *http.Request) {
		RecordingsAdminBulkUploadYTApply(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/admin/recordings/youtube-slots", func(w http.ResponseWriter, r *http.Request) {
		RecordingsYouTubeSlots(w, r, app)
	}).Methods("GET", "POST")
	r.HandleFunc("/{conf}/admin/recordings/{id}", func(w http.ResponseWriter, r *http.Request) {
		RecordingsAdminDetail(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/{conf}/admin/recordings/{id}/upload-yt", func(w http.ResponseWriter, r *http.Request) {
		RecordingsAdminUploadYT(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/admin/recordings/{id}/schedule", func(w http.ResponseWriter, r *http.Request) {
		RecordingsAdminSchedule(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/admin/recordings/{id}/file", func(w http.ResponseWriter, r *http.Request) {
		RecordingsAdminUploadSourceFile(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/admin/recordings/{id}/schedule-x", func(w http.ResponseWriter, r *http.Request) {
		RecordingsAdminScheduleXBroadcast(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/admin/recordings/{id}/status", func(w http.ResponseWriter, r *http.Request) {
		RecordingsAdminJobStatus(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/{conf}/admin/recordings/{id}/x-status", func(w http.ResponseWriter, r *http.Request) {
		RecordingsAdminXJobStatus(w, r, app)
	}).Methods("GET")

	// Dev-only smoke endpoint for the self-hosted ICS pipeline.
	// Production registrations of the route are blocked at the
	// handler boundary (TrialCalInvite checks ctx.Env.Prod).
	r.HandleFunc("/trial-cal-invite", func(w http.ResponseWriter, r *http.Request) {
		TrialCalInvite(w, r, app)
	}).Methods("GET")

	r.HandleFunc("/admin/orgs", func(w http.ResponseWriter, r *http.Request) {
		OrgList(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/admin/org-applications", func(w http.ResponseWriter, r *http.Request) {
		OrganizationApplicationAdminList(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/admin/org-applications/{applicationID}", func(w http.ResponseWriter, r *http.Request) {
		OrganizationApplicationAdminDetail(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/admin/org-applications/{applicationID}", func(w http.ResponseWriter, r *http.Request) {
		OrganizationApplicationAdminReview(w, r, app)
	}).Methods("POST")

	r.HandleFunc("/admin/orgs/new", func(w http.ResponseWriter, r *http.Request) {
		OrgNew(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/admin/orgs/new", func(w http.ResponseWriter, r *http.Request) {
		OrgCreate(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/orgs/upload-logo", func(w http.ResponseWriter, r *http.Request) {
		OrgLogoUpload(w, r, app)
	}).Methods("POST")

	r.HandleFunc("/admin/orgs/{ref}", func(w http.ResponseWriter, r *http.Request) {
		OrgDetail(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/admin/orgs/{ref}", func(w http.ResponseWriter, r *http.Request) {
		OrgSave(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/orgs/{ref}/visibility", func(w http.ResponseWriter, r *http.Request) {
		OrgUpdateVisibility(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/orgs/{ref}/members", func(w http.ResponseWriter, r *http.Request) {
		OrgMemberAdd(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/orgs/{ref}/members/{personID}/role", func(w http.ResponseWriter, r *http.Request) {
		OrgMemberRoleUpdate(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/orgs/{ref}/members/{personID}/remove", func(w http.ResponseWriter, r *http.Request) {
		OrgMemberRemove(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/orgs/{ref}/invites", func(w http.ResponseWriter, r *http.Request) {
		OrgMemberInviteCreate(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/orgs/{ref}/invites/{inviteID}/replace", func(w http.ResponseWriter, r *http.Request) {
		OrgPendingInviteReplace(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/orgs/{ref}/invites/{inviteID}/role", func(w http.ResponseWriter, r *http.Request) {
		OrgPendingInviteRoleUpdate(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/admin/orgs/{ref}/invites/{inviteID}/revoke", func(w http.ResponseWriter, r *http.Request) {
		OrgPendingInviteRevoke(w, r, app)
	}).Methods("POST")

	r.HandleFunc("/{conf}/admin/sponsors", func(w http.ResponseWriter, r *http.Request) {
		SponsorshipsList(w, r, app)
	}).Methods("GET")

	r.HandleFunc("/{conf}/admin/sponsors/new", func(w http.ResponseWriter, r *http.Request) {
		SponsorshipCreate(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/admin/sponsors/people/search", func(w http.ResponseWriter, r *http.Request) {
		SponsorshipPersonSearch(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/{conf}/admin/sponsors/{ref}", func(w http.ResponseWriter, r *http.Request) {
		SponsorshipUpdate(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/admin/sponsors/{ref}/delete", func(w http.ResponseWriter, r *http.Request) {
		SponsorshipDelete(w, r, app)
	}).Methods("POST")

	r.HandleFunc("/{conf}/admin/social", func(w http.ResponseWriter, r *http.Request) {
		SocialAdmin(w, r, app)
	}).Methods("GET")

	r.HandleFunc("/{conf}/admin/social/media", func(w http.ResponseWriter, r *http.Request) {
		SocialMediaUpload(w, r, app)
	}).Methods("POST")

	r.HandleFunc("/{conf}/admin/social/post", func(w http.ResponseWriter, r *http.Request) {
		SocialPost(w, r, app)
	}).Methods("POST")

	r.HandleFunc("/{conf}/admin/speakers", func(w http.ResponseWriter, r *http.Request) {
		SpeakerAdmin(w, r, app)
	}).Methods("GET")

	r.HandleFunc("/{conf}/admin/speakers/featured", func(w http.ResponseWriter, r *http.Request) {
		SpeakerAdminFeatured(w, r, app)
	}).Methods("POST")

	r.HandleFunc("/{conf}/admin/speakers/new", func(w http.ResponseWriter, r *http.Request) {
		SpeakerAdminNew(w, r, app)
	}).Methods("GET", "POST")

	r.HandleFunc("/{conf}/admin/speakers/{speakerID}/refresh-cards", func(w http.ResponseWriter, r *http.Request) {
		AdminSpeakerRefreshCards(w, r, app)
	}).Methods("POST")

	r.HandleFunc("/{conf}/admin/speakers/{speakerID}/edit", func(w http.ResponseWriter, r *http.Request) {
		SpeakerAdminEdit(w, r, app)
	}).Methods("GET", "POST")

	r.HandleFunc("/{conf}/admin/speakerconfs/{speakerConfID}/edit", func(w http.ResponseWriter, r *http.Request) {
		SpeakerConfAdminEdit(w, r, app)
	}).Methods("GET", "POST")

	r.HandleFunc("/{conf}/admin/speakers/email", func(w http.ResponseWriter, r *http.Request) {
		SpeakerAdminBulkEmail(w, r, app)
	}).Methods("POST")

	r.HandleFunc("/{conf}/admin/registrations", func(w http.ResponseWriter, r *http.Request) {
		RegistrationsAdmin(w, r, app)
	}).Methods("GET")

	r.HandleFunc("/{conf}/admin/registrations/email", func(w http.ResponseWriter, r *http.Request) {
		RegistrationsAdminBulkEmail(w, r, app)
	}).Methods("POST")

	r.HandleFunc("/{conf}/admin/registrations/check-in", func(w http.ResponseWriter, r *http.Request) {
		RegistrationsAdminBulkCheckIn(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/admin/registrations/merch/{itemID}/pickup", func(w http.ResponseWriter, r *http.Request) {
		RegistrationsAdminMerchPickup(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/admin/missives", func(w http.ResponseWriter, r *http.Request) {
		ConferenceMissivesAdmin(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/{conf}/admin/missives/campaigns/{campaignID}", func(w http.ResponseWriter, r *http.Request) {
		ConferenceMissiveCampaignEdit(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/{conf}/admin/missives/campaigns/{campaignID}", func(w http.ResponseWriter, r *http.Request) {
		ConferenceMissiveCampaignUpdate(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/admin/missives/campaigns/{campaignID}/test-send", func(w http.ResponseWriter, r *http.Request) {
		ConferenceMissiveCampaignTestSend(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/admin/missives/upload-image", func(w http.ResponseWriter, r *http.Request) {
		ConferenceMissiveCampaignUploadImage(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/admin/missives/test-automation", func(w http.ResponseWriter, r *http.Request) {
		ConferenceMissivesTestAutomation(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/admin/missives/dev-generate-all", func(w http.ResponseWriter, r *http.Request) {
		ConferenceMissivesDevGenerateAll(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/admin/missives/dev-send-all", func(w http.ResponseWriter, r *http.Request) {
		ConferenceMissivesDevSendAll(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/admin/missives/occurrences/{occurrenceID}", func(w http.ResponseWriter, r *http.Request) {
		ConferenceMissiveDraftEdit(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/{conf}/admin/missives/occurrences/{occurrenceID}", func(w http.ResponseWriter, r *http.Request) {
		ConferenceMissiveDraftUpdate(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/admin/missives/occurrences/{occurrenceID}/test-send", func(w http.ResponseWriter, r *http.Request) {
		ConferenceMissiveDraftTestSend(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/admin/missives/occurrences/{occurrenceID}/cancel", func(w http.ResponseWriter, r *http.Request) {
		ConferenceMissiveOccurrenceCancel(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/admin/missives/occurrences/{occurrenceID}/rebuild", func(w http.ResponseWriter, r *http.Request) {
		ConferenceMissiveOccurrenceRebuild(w, r, app)
	}).Methods("POST")

	r.HandleFunc("/{conf}/admin/applicants", func(w http.ResponseWriter, r *http.Request) {
		ProposalAdmin(w, r, app)
	}).Methods("GET")

	r.HandleFunc("/{conf}/admin", func(w http.ResponseWriter, r *http.Request) {
		OrganizerDashboard(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/{conf}/admin/", func(w http.ResponseWriter, r *http.Request) {
		OrganizerDashboard(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/{conf}/admin/details", func(w http.ResponseWriter, r *http.Request) {
		GlobalAdminEventDetails(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/{conf}/admin/details", func(w http.ResponseWriter, r *http.Request) {
		GlobalAdminUpdateConfDetails(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/admin/details/confinfo", func(w http.ResponseWriter, r *http.Request) {
		GlobalAdminUpdateConfInfo(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/admin/details/ticket", func(w http.ResponseWriter, r *http.Request) {
		GlobalAdminUpdateConfTicket(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/admin/details/milestone", func(w http.ResponseWriter, r *http.Request) {
		GlobalAdminUpdateConfMilestone(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/admin/details/merch-upsells", func(w http.ResponseWriter, r *http.Request) {
		GlobalAdminUpdateConfMerchUpsells(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/admin/state", func(w http.ResponseWriter, r *http.Request) {
		GlobalAdminUpdateConfState(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/admin/review", func(w http.ResponseWriter, r *http.Request) {
		ReviewProposals(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/{conf}/admin/review/{proposalID}/{action}", func(w http.ResponseWriter, r *http.Request) {
		ReviewProposalAction(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/admin/proposal/{proposalID}/invite", func(w http.ResponseWriter, r *http.Request) {
		AdminProposalInviteLink(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/{conf}/admin/proposal/{proposalID}/edit", func(w http.ResponseWriter, r *http.Request) {
		AdminEditProposal(w, r, app)
	}).Methods("GET", "POST")
	r.HandleFunc("/{conf}/admin/proposal/{proposalID}/resources", func(w http.ResponseWriter, r *http.Request) {
		AdminTalkResources(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/admin/proposal/{proposalID}/recording", func(w http.ResponseWriter, r *http.Request) {
		AdminAttachRecording(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/admin/proposal/{proposalID}/speakers/attach", func(w http.ResponseWriter, r *http.Request) {
		AdminEditProposalAttachSpeaker(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/admin/proposal/{proposalID}/speakers/{speakerConfID}/remove", func(w http.ResponseWriter, r *http.Request) {
		AdminProposalRemoveSpeaker(w, r, app)
	}).Methods("POST")

	r.HandleFunc("/{conf}/admin/invite-speaker", func(w http.ResponseWriter, r *http.Request) {
		AdminInviteSpeaker(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/{conf}/admin/invite-speaker", func(w http.ResponseWriter, r *http.Request) {
		AdminInviteSpeakerSubmit(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/admin/invite-speaker/sent", func(w http.ResponseWriter, r *http.Request) {
		AdminInviteSpeakerSent(w, r, app)
	}).Methods("GET")

	r.HandleFunc("/{conf}/admin/hotels", func(w http.ResponseWriter, r *http.Request) {
		HotelsAdmin(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/{conf}/admin/hotels", func(w http.ResponseWriter, r *http.Request) {
		HotelsAdminSave(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/admin/hotels/upload-img", func(w http.ResponseWriter, r *http.Request) {
		HotelImageUpload(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/admin/satellites", func(w http.ResponseWriter, r *http.Request) {
		SatelliteEventsAdmin(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/{conf}/admin/satellites", func(w http.ResponseWriter, r *http.Request) {
		SatelliteEventsAdminSave(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/admin/satellites/upload-img", func(w http.ResponseWriter, r *http.Request) {
		SatelliteEventsAdminImageUpload(w, r, app)
	}).Methods("POST")

	r.HandleFunc("/{conf}/admin/schedule", func(w http.ResponseWriter, r *http.Request) {
		ScheduleConf(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/{conf}/admin/cliparts", func(w http.ResponseWriter, r *http.Request) {
		AdminCliparts(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/{conf}/admin/cliparts/{proposalID}", func(w http.ResponseWriter, r *http.Request) {
		AdminClipartsUpload(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/admin/social-cards.zip", func(w http.ResponseWriter, r *http.Request) {
		AdminSocialCardsZip(w, r, app)
	}).Methods("GET")

	r.HandleFunc("/{conf}/admin/run-of-show", func(w http.ResponseWriter, r *http.Request) {
		RunOfShowAdmin(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/{conf}/admin/run-of-show/adjust", func(w http.ResponseWriter, r *http.Request) {
		RunOfShowAdjust(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/run-of-show", func(w http.ResponseWriter, r *http.Request) {
		RunOfShowPublic(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/{conf}/run-of-show/events", func(w http.ResponseWriter, r *http.Request) {
		RunOfShowEvents(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/{conf}/admin/schedule/sendcal-updates", func(w http.ResponseWriter, r *http.Request) {
		ScheduleSendCalUpdates(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/admin/schedule/place", func(w http.ResponseWriter, r *http.Request) {
		SchedulePlace(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/admin/schedule/unplace", func(w http.ResponseWriter, r *http.Request) {
		ScheduleUnplace(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/admin/schedule/resize", func(w http.ResponseWriter, r *http.Request) {
		ScheduleResize(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/admin/schedule/add-hackathon", func(w http.ResponseWriter, r *http.Request) {
		ScheduleAddHackathon(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/admin/schedule/add-talk", func(w http.ResponseWriter, r *http.Request) {
		ScheduleAddTalk(w, r, app)
	}).Methods("POST")

	r.HandleFunc("/{conf}/admin/applicants/email", func(w http.ResponseWriter, r *http.Request) {
		ProposalAdminBulkEmail(w, r, app)
	}).Methods("POST")

	r.HandleFunc("/{conf}/admin/applicants/accept", func(w http.ResponseWriter, r *http.Request) {
		ProposalAdminAccept(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/admin/applicants/resend-tickets", func(w http.ResponseWriter, r *http.Request) {
		AdminResendSpeakerTickets(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/admin/applicants/{proposalID}/cancel", func(w http.ResponseWriter, r *http.Request) {
		AdminCancelTalk(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/admin/applicants/{proposalID}/refresh-card", func(w http.ResponseWriter, r *http.Request) {
		AdminProposalRefreshCard(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/admin/proposals/{proposalID}/sendcal", func(w http.ResponseWriter, r *http.Request) {
		AdminProposalSendCal(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/admin/applicants/sendcal-all", func(w http.ResponseWriter, r *http.Request) {
		AdminProposalSendCalAll(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/admin/speakers/sendcal", func(w http.ResponseWriter, r *http.Request) {
		if id := requireConfAdmin(w, r, app); id == nil {
			return
		}
		SendCals(w, r, app)

		params := mux.Vars(r)
		confTag := params["conf"]
		http.Redirect(w, r, "/"+confTag+"/admin/speakers?flash=Calendar+invites+sent", http.StatusFound)
	}).Methods("GET", "POST")

	// 301-redirect every legacy admin URL (/admin/{tag}/...,
	// /vols/admin/{tag}/..., etc.) to the new /{conf}/{role}/...
	// shape. Registered last so it doesn't shadow live routes.
	RegisterAdminRedirects(r)

	// Public conf routes — canonical short form `/{tag}`. Registered
	// last among single-segment routes so the literal entries above
	// (/dashboard, /login, /talk, /sponsor, /privacy, the theme
	// aliases, ...) win first. Unknown {conf} falls through to a
	// clean 404 via the handlers' FindConf branch.
	r.HandleFunc("/{conf}/agenda", func(w http.ResponseWriter, r *http.Request) {
		RenderConfAgenda(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/{conf}/speakers", func(w http.ResponseWriter, r *http.Request) {
		RenderConfSpeakers(w, r, app)
	}).Methods("GET")
	for _, translation := range conferenceCatalog.Events {
		event, language := translation.Event, translation.Locale
		r.HandleFunc("/"+language+"/"+event, func(w http.ResponseWriter, r *http.Request) {
			r = mux.SetURLVars(r, map[string]string{"conf": event, "locale": language})
			RenderConf(w, r, app)
		}).Methods("GET")
	}
	r.HandleFunc("/{conf}", func(w http.ResponseWriter, r *http.Request) {
		RenderConf(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/{conf}/satellites/new", func(w http.ResponseWriter, r *http.Request) {
		SatelliteEventSuggest(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/{conf}/satellites/new", func(w http.ResponseWriter, r *http.Request) {
		SatelliteEventSuggestSubmit(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/satellites/upload-img", func(w http.ResponseWriter, r *http.Request) {
		SatelliteEventSuggestImageUpload(w, r, app)
	}).Methods("POST")
	r.HandleFunc("/{conf}/talks", func(w http.ResponseWriter, r *http.Request) {
		params := mux.Vars(r)
		redirectToConfAgenda(w, r, params["conf"])
	}).Methods("GET")
	r.HandleFunc("/{conf}/talk/{anchor}/calendar.ics", func(w http.ResponseWriter, r *http.Request) {
		TalkPublicICS(w, r, app)
	}).Methods("GET")
	r.HandleFunc("/{conf}/success", func(w http.ResponseWriter, r *http.Request) {
		RenderConfSuccess(w, r, app)
	}).Methods("GET", "POST")

	// Create a file server to serve static files from the "static" directory.
	// Wrap with a Cache-Control: max-age=3600 header so browsers
	// can serve cached copies without revalidating. http.FileServer
	// already emits Last-Modified, so deployments still invalidate
	// stale assets within the hour via conditional GET / 304s.
	fs := http.FileServer(http.Dir("static"))
	r.PathPrefix("/static/").Handler(http.StripPrefix("/static/", staticCache(fs)))

	return requestLog(app, redirectTrailingSlash(noIndexRobots(redirectRenamedConferences(r)))), nil
}

func getFaviconHandler(name string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		http.ServeFile(w, r, fmt.Sprintf("static/favicon/%s", name))
	}
}

func addFaviconRoutes(r *mux.Router) error {
	files, err := ioutil.ReadDir("static/favicon/")
	if err != nil {
		return err
	}

	/* If asked for a favicon, we'll serve it up */
	for _, file := range files {
		if file.IsDir() {
			continue
		}
		r.HandleFunc(fmt.Sprintf("/%s", file.Name()), getFaviconHandler(file.Name())).Methods("GET")
	}

	return nil
}

func listConfs(w http.ResponseWriter, ctx *config.AppContext) []*types.Conf {
	var confs types.ConfList
	var err error
	confs, err = cachedConfs(ctx)
	if err != nil {
		// FIXME add an internal error page
		http.Error(w, "Unable to load confereneces, please try again later", http.StatusInternalServerError)
		ctx.Err.Printf("/conf-reload conf load failed ! %s", err.Error())
		return nil
	}

	sort.Sort(&confs)
	return confs
}

func listVolunteerConfs(w http.ResponseWriter, ctx *config.AppContext) []*types.Conf {
	confs := listConfs(w, ctx)
	if confs == nil {
		return nil
	}
	var out []*types.Conf
	for _, conf := range confs {
		if conf != nil && conf.VolunteerOpen() {
			out = append(out, conf)
		}
	}
	return out
}

func listJobs(w http.ResponseWriter, ctx *config.AppContext) []*types.JobType {
	var jobs types.JobsList
	var err error
	jobs, err = getters.ListJobTypes(ctx)
	if err != nil {
		// FIXME add an internal error page
		http.Error(w, "Unable to load jobs, please try again later", http.StatusInternalServerError)
		ctx.Err.Printf("jobs load failed ! %s", err.Error())
		return nil
	}

	sort.Sort(&jobs)
	return jobs
}

func handle404(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	w.WriteHeader(http.StatusNotFound)
	ctx.Infos.Printf("404'd: %s", r.URL.Path)

	confs, err := cachedConfs(ctx)
	if err != nil {
		ctx.Err.Printf("404 conference cache: %s", err)
		confs = nil
	}
	if err := ctx.TemplateCache.ExecuteTemplate(w, "embeds/404.tmpl", &HomePageData{
		Confs: confs,
		Year:  helpers.CurrentYear(),
	}); err != nil {
		ctx.Err.Printf("/404 ExecuteTemplate failed: %s", err)
	}
}

// discountSessionKey is the SCS session key under which a per-conf
// discount code from a /{tag}?code= visit is stashed. Per-conf
// scoping keeps codes from one event from leaking into another's
// checkout flow when a visitor browses multiple confs in the same
// session.
func discountSessionKey(confTag string) string {
	return "disc:" + confTag
}

// affiliateSessionKey is the parallel slot for silent (%0) affiliate
// codes — the buyer never sees a discount UI, but the code rides
// through to checkout via a hidden form input so the affiliate still
// gets credit.
func affiliateSessionKey(confTag string) string {
	return "aff:" + confTag
}

func checkoutAddOnsSessionKey(confTag string) string {
	return "checkout-addons:" + confTag
}

func checkoutEmailSessionKey(confTag string) string {
	return "checkout-email:" + confTag
}

// affiliateMath returns (saved, earned) for one checkout. Inputs +
// outputs share a single unit — sats in this codebase, but the math
// is unit-agnostic. preDiscountPerTicket is the per-ticket list
// price BEFORE any discount; paidTotal is what the buyer actually
// paid; count is the number of tickets. Inputs should be in the same
// unit, usually fiat cents. The 20% ceiling is fixed: affiliates earn
// whatever's left after the buyer's actual savings come out of that
// ceiling. Both outputs are floored at zero to avoid negatives leaking
// into Notion.
func affiliateMath(preDiscountPerTicket, count, paidTotal int64) (saved, earned int64) {
	original := preDiscountPerTicket * count
	ceiling := original * 20 / 100
	saved = original - paidTotal
	if saved < 0 {
		saved = 0
	}
	earned = ceiling - saved
	if earned < 0 {
		earned = 0
	}
	return saved, earned
}

// recordAffiliateUsageFromCheckout writes one AffiliateUsage row to
// Notion when a successful checkout consumed a discount code that
// has an AffiliateEmail set. The list price + paid total arrive in
// fiat cents (whatever currency the tier was priced in). Saved/Earned
// are split in fiat cents first, then converted to sats. Doing the
// split before BTC conversion keeps a %20 buyer discount from leaving
// tiny EarnedSats remainders due to spot-price or rounding drift.
//
// preDiscountCentsStr is a string from webhook metadata (Stripe map
// / OpenNode struct); missing or unparseable means we skip recording
// rather than guessing. CoinGecko fetch failures also skip — a
// missing row is recoverable (re-run a backfill); a bogus row is
// not. Failures are logged, never fatal.
func recordAffiliateUsageFromCheckout(ctx *config.AppContext, conf *types.Conf, entry *types.Entry, preDiscountCentsStr string) {
	if conf == nil || entry == nil || entry.DiscountRef == "" {
		return
	}
	disc, err := getters.GetDiscountByRef(ctx, entry.DiscountRef)
	if err != nil || disc == nil || disc.AffiliateEmail == "" {
		// Non-affiliate code — nothing to record. Errors are
		// silent because the discount might just be missing
		// from cache mid-refresh.
		return
	}
	preDiscountCents, err := strconv.ParseInt(strings.TrimSpace(preDiscountCentsStr), 10, 64)
	if err != nil || preDiscountCents <= 0 {
		ctx.Err.Printf("affiliate usage skip %s: missing pre-discount-cents (%q)", disc.CodeName, preDiscountCentsStr)
		return
	}
	count := int64(len(entry.Items))
	if count <= 0 {
		return
	}
	currency := strings.TrimSpace(entry.Currency)
	if currency == "" {
		ctx.Err.Printf("affiliate usage skip %s: empty entry.Currency", disc.CodeName)
		return
	}
	savedCents, earnedCents := affiliateMath(preDiscountCents, count, entry.Total)
	savedSats, err := coingecko.CentsToSats(savedCents, currency)
	if err != nil {
		ctx.Err.Printf("affiliate usage skip %s: coingecko saved cents→sats (%s): %s", disc.CodeName, currency, err)
		return
	}
	earnedSats, err := coingecko.CentsToSats(earnedCents, currency)
	if err != nil {
		ctx.Err.Printf("affiliate usage skip %s: coingecko earned cents→sats (%s): %s", disc.CodeName, currency, err)
		return
	}
	err = getters.RecordAffiliateUsage(ctx, getters.AffiliateUsageInput{
		CodeName:       disc.CodeName,
		AffiliateEmail: disc.AffiliateEmail,
		ConfTag:        conf.Tag,
		SavedSats:      savedSats,
		EarnedSats:     earnedSats,
		TicketsCount:   uint(count),
	})
	if err != nil {
		ctx.Err.Printf("affiliate usage record %s for %s: %s", disc.CodeName, disc.AffiliateEmail, err)
	}
}

// groupSatsCommas formats an int64 sat amount with thousands
// separators, e.g. 1234567 → "1,234,567". Negative values keep the
// minus before the grouped digits.
func groupSatsCommas(sats int64) string {
	neg := sats < 0
	if neg {
		sats = -sats
	}
	str := strconv.FormatInt(sats, 10)
	n := len(str)
	if n <= 3 {
		if neg {
			return "-" + str
		}
		return str
	}
	var b strings.Builder
	pre := n % 3
	if pre > 0 {
		b.WriteString(str[:pre])
		if n > pre {
			b.WriteByte(',')
		}
	}
	for i := pre; i < n; i += 3 {
		b.WriteString(str[i : i+3])
		if i+3 < n {
			b.WriteByte(',')
		}
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}

// formatBitcoinAmount renders a sat amount as a fixed-precision
// BTC decimal string ("0.00012345"), with the leading zeros + the
// "0." prefix wrapped in <span class="text-gray-400"> so the
// surrounding paragraph color (e.g. text-green-700) only reaches
// the significant digits. Amounts ≥ 1 BTC start with the integer
// part and render in full color, no leading-zero span.
func formatBitcoinAmount(sats int64) template.HTML {
	neg := sats < 0
	if neg {
		sats = -sats
	}
	whole := sats / 100_000_000
	frac := sats % 100_000_000
	full := fmt.Sprintf("%d.%08d", whole, frac)

	// First non-zero digit (the decimal point and leading zeros all
	// stay in the grey prefix; everything from the first 1-9 onward
	// inherits the paragraph color).
	splitIdx := -1
	for i := 0; i < len(full); i++ {
		c := full[i]
		if c >= '1' && c <= '9' {
			splitIdx = i
			break
		}
	}
	prefix := ""
	if neg {
		prefix = "-"
	}
	if splitIdx < 0 {
		// 0.00000000 — fully zero.
		return template.HTML(fmt.Sprintf(`%s<span class="text-gray-400">%s</span>`, prefix, full))
	}
	if splitIdx == 0 {
		// ≥ 1 BTC — starts with a significant digit.
		return template.HTML(prefix + full)
	}
	return template.HTML(fmt.Sprintf(`%s<span class="text-gray-400">%s</span>%s`, prefix, full[:splitIdx], full[splitIdx:]))
}

func calcTixHMAC(ctx *config.AppContext, conf *types.Conf, tixPrice uint, discountPrice uint, discountCode string) string {
	mac := hmac.New(sha256.New, ctx.Env.HMACKey[:])
	mac.Write([]byte(conf.Ref))
	priceBytes := make([]byte, 8)
	binary.LittleEndian.PutUint64(priceBytes, uint64(tixPrice))
	mac.Write(priceBytes)
	binary.LittleEndian.PutUint64(priceBytes, uint64(discountPrice))
	mac.Write(priceBytes)
	mac.Write([]byte(discountCode))
	return hex.EncodeToString(mac.Sum(nil))
}

// effectiveDiscountCode picks which of the two form-carried codes
// drives checkout: a buyer-typed Discount wins over a silent
// AffiliateCode. The override semantic — "type a different code
// and the prior affiliate's credit is dropped" — falls out of this:
// the discount-ref recorded on the entry is whatever the effective
// code resolves to, so RecordAffiliateUsage only fires for the
// code that was actually applied.
func effectiveDiscountCode(typedCode, affiliateCode string) string {
	if strings.TrimSpace(typedCode) != "" {
		return typedCode
	}
	return affiliateCode
}

func ReloadConf(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	if id := requireGlobalAdmin(w, r, ctx); id == nil {
		return
	}

	confs, err := getters.ListConfs(ctx)
	if err != nil {
		http.Error(w, "Unable to load confereneces, please try again later", http.StatusInternalServerError)
		ctx.Err.Printf("/conf-reload conf load failed ! %s", err.Error())
		return
	}
	for _, conf := range confs {
		getters.UpdateSoldTix(ctx, conf)
	}

	/* We redirect to home on success */
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func RenderWhoIs(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	people, err := buildWhoIsDirectory(ctx)
	if err != nil {
		http.Error(w, "Unable to load speaker directory, please try again later", http.StatusInternalServerError)
		ctx.Err.Printf("/whois build directory failed: %s", err)
		return
	}
	directoryPeople := people
	allCount := len(people)
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	topic := slugifyPublicID(r.URL.Query().Get("topic"))
	event := slugifyPublicID(r.URL.Query().Get("event"))
	eventOptions := whoIsEventOptions(people)
	if query != "" || topic != "" || event != "" {
		people = filterWhoIsPeople(people, query, topic, event)
	}
	talkCount, projectCount, editionCount := whoIsTotals(people)
	if err := ctx.TemplateCache.ExecuteTemplate(w, "whois.tmpl", &WhoIsPage{
		People:        people,
		ArchiveRain:   whoIsPeopleRain(people),
		AllCount:      allCount,
		TalkCount:     talkCount,
		ProjectCount:  projectCount,
		EditionCount:  editionCount,
		Query:         query,
		Topic:         topic,
		Event:         event,
		EventOptions:  eventOptions,
		Year:          helpers.CurrentYear(),
		SocialCardURL: siteSocialCardPath("whois", "", whoIsSocialCard(ctx, directoryPeople)),
	}); err != nil {
		http.Error(w, "Unable to load speaker directory, please try again later", http.StatusInternalServerError)
		ctx.Err.Printf("/whois ExecuteTemplate failed: %s", err.Error())
		return
	}
}

func RenderWhoIsProfile(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	slug := strings.TrimSpace(mux.Vars(r)["speaker"])
	if slug == "" {
		handle404(w, r, ctx)
		return
	}
	person, err := findWhoIsPerson(ctx, slug)
	if err != nil {
		http.Error(w, "Unable to load speaker profile, please try again later", http.StatusInternalServerError)
		ctx.Err.Printf("/whois/%s build directory failed: %s", slug, err)
		return
	}
	if person == nil {
		handle404(w, r, ctx)
		return
	}
	pgpKeys, err := getters.ListPersonPGPKeys(ctx, person.Speaker.ID, true)
	if err != nil {
		http.Error(w, "Unable to load profile keys", http.StatusInternalServerError)
		return
	}
	badgeCollection := loadWhoIsBadgeCollection(r, ctx, person, "/whois/"+slug, true)
	manageBadgesURL := ""
	updateProfileURL := whoIsProfileEditURL(ctx, r, person)
	if updateProfileURL != "" {
		manageBadgesURL = "/dashboard/profile/badges"
	}
	if err := ctx.TemplateCache.ExecuteTemplate(w, "whois_profile.tmpl", &WhoIsProfilePage{
		Person:           person,
		PGPKeys:          pgpKeys,
		BadgeCollection:  badgeCollection,
		UpdateProfileURL: updateProfileURL,
		ManageBadgesURL:  manageBadgesURL,
		Year:             helpers.CurrentYear(),
		SocialCardURL:    siteSocialCardPath("person", person.PublicID, personSocialCard(ctx, person)),
	}); err != nil {
		http.Error(w, "Unable to load speaker profile, please try again later", http.StatusInternalServerError)
		ctx.Err.Printf("/whois/%s ExecuteTemplate failed: %s", slug, err.Error())
	}
}

func publicWhoIsBadgeProfile(profile *WhoIsBadgeProfile) *WhoIsBadgeProfile {
	if profile == nil {
		return nil
	}
	issued := make([]WhoIsIssuedBadge, 0, len(profile.Issued))
	for _, badge := range profile.Issued {
		if badge.Award.Revocation == nil {
			issued = append(issued, badge)
		}
	}
	return &WhoIsBadgeProfile{Issued: issued, Pending: profile.Pending}
}

// Only not-yet-issued grants may be displayed from local state. Issued awards
// must come from Studio's active-only profile API: absence can mean expiration
// or revocation, and an unavailable API cannot confirm current validity.
func whoIsBadgeGrants(grants []*types.OrganizationBadgeGrant) []*WhoIsBadgeGrant {
	result := make([]*WhoIsBadgeGrant, 0, len(grants))
	for _, grant := range grants {
		if grant == nil || grant.AwardEventID != "" || grant.AcceptanceEventID != "" || grant.IssuedAt != nil || grant.AcceptedAt != nil {
			continue
		}
		switch grant.State {
		case getters.BadgeGrantStateGranted, getters.BadgeGrantStateReady, getters.BadgeGrantStateDeliveryError:
			result = append(result, &WhoIsBadgeGrant{OrganizationBadgeGrant: grant, Issuer: whoIsBadgeIssuer(grant)})
		}
	}
	return result
}

func attachWhoIsBadgeIssuers(profile *WhoIsBadgeProfile, grants []*types.OrganizationBadgeGrant) {
	if profile == nil {
		return
	}
	byEventID := make(map[string]*types.OrganizationBadgeGrant)
	byPubkey := make(map[string]*types.OrganizationBadgeGrant)
	for _, grant := range grants {
		if grant == nil {
			continue
		}
		issuer := whoIsBadgeIssuer(grant)
		if issuer.Name == "" {
			continue
		}
		if grant.AwardEventID != "" {
			byEventID[grant.AwardEventID] = grant
		}
		if grant.IssuerPubkey != "" {
			byPubkey[grant.IssuerPubkey] = grant
		}
	}
	for index := range profile.Issued {
		badge := &profile.Issued[index]
		grant := byEventID[badge.Award.EventID]
		if grant == nil {
			grant = byPubkey[badge.Definition.IssuerPubkey]
		}
		if grant != nil {
			badge.Issuer = whoIsBadgeIssuer(grant)
			badge.GrantID = grant.ID
		}
	}
	for index := range profile.Pending {
		badge := &profile.Pending[index]
		grant := byPubkey[badge.IssuerPubkey]
		if grant == nil && badge.Badge != nil {
			grant = byPubkey[badge.Badge.IssuerPubkey]
		}
		if grant != nil {
			badge.Issuer = whoIsBadgeIssuer(grant)
		}
	}
}

func whoIsBadgeIssuer(grant *types.OrganizationBadgeGrant) WhoIsBadgeIssuer {
	if grant == nil {
		return WhoIsBadgeIssuer{}
	}
	issuer := WhoIsBadgeIssuer{
		Pubkey:  strings.TrimSpace(grant.IssuerPubkey),
		Name:    strings.TrimSpace(grant.OrganizationName),
		LogoURL: strings.TrimSpace(grant.OrganizationLogoURL),
	}
	reference := strings.TrimSpace(grant.OrganizationSlug)
	if reference == "" {
		reference = strings.TrimSpace(grant.OrganizationID)
	}
	if reference != "" {
		issuer.ProfileURL = "/organizations/" + url.PathEscape(reference)
	}
	return issuer
}

func pendingBadgeGrants(grants []*types.OrganizationBadgeGrant) []*types.OrganizationBadgeGrant {
	result := make([]*types.OrganizationBadgeGrant, 0, len(grants))
	for _, grant := range grants {
		if grant != nil && (grant.State == getters.BadgeGrantStateGranted || grant.State == getters.BadgeGrantStateReady || grant.State == getters.BadgeGrantStateDeliveryError) {
			result = append(result, grant)
		}
	}
	return result
}

func RenderWhoIsArchive(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	slug := strings.TrimSpace(mux.Vars(r)["speaker"])
	if slug == "" {
		handle404(w, r, ctx)
		return
	}
	person, err := findWhoIsPerson(ctx, slug)
	if err != nil {
		http.Error(w, "Unable to load speaker archive, please try again later", http.StatusInternalServerError)
		ctx.Err.Printf("/whois/%s/archive build directory failed: %s", slug, err)
		return
	}
	if person == nil {
		handle404(w, r, ctx)
		return
	}

	pastBlocks := whoIsArchiveBlocks(person)
	archiveYears, archiveSessions := dashboardArchiveYears(pastBlocks)
	photo := ""
	name := ""
	if person.Speaker != nil {
		photo = person.Speaker.Photo
		name = person.Speaker.Name
	}
	var encodedEmail, encodedHMAC string
	canEdit := false
	if person.Speaker != nil {
		id, _ := auth.Resolve(r, ctx)
		if id != nil && id.PersonID == person.Speaker.ID {
			canEdit = true
		}
	}
	page := &DashboardPage{
		Name:             name,
		Photo:            photo,
		Email:            encodedEmail,
		HMAC:             encodedHMAC,
		Speaker:          person.Speaker,
		PastBlocks:       pastBlocks,
		ArchiveYears:     archiveYears,
		ArchiveSessions:  archiveSessions,
		ArchiveOwnerName: name,
		ArchiveOwnerPath: "/whois/" + person.PublicID,
		ArchiveIsPublic:  true,
		CanEditArchive:   canEdit,
		FlashMessage:     r.URL.Query().Get("flash"),
		FlashError:       r.URL.Query().Get("error"),
		BaseURI:          ctx.Env.GetURI(),
		Year:             helpers.CurrentYear(),
	}
	if err := ctx.TemplateCache.ExecuteTemplate(w, "dashboard_archive.tmpl", page); err != nil {
		http.Error(w, "Unable to load speaker archive, please try again later", http.StatusInternalServerError)
		ctx.Err.Printf("/whois/%s/archive ExecuteTemplate failed: %s", slug, err)
	}
}

func findWhoIsPerson(ctx *config.AppContext, slug string) (*WhoIsPerson, error) {
	people, err := buildWhoIsDirectory(ctx)
	if err != nil {
		return nil, err
	}
	for _, person := range people {
		if person != nil && person.PublicID == slug {
			return person, nil
		}
	}
	return nil, nil
}

func whoIsArchiveBlocks(person *WhoIsPerson) []*EventBlock {
	if person == nil {
		return nil
	}
	byTag := map[string]*EventBlock{}
	block := func(conf *types.Conf) *EventBlock {
		if conf == nil || conf.Tag == "" {
			return nil
		}
		if existing := byTag[conf.Tag]; existing != nil {
			return existing
		}
		eb := &EventBlock{Conf: conf}
		byTag[conf.Tag] = eb
		return eb
	}
	for _, conf := range person.Editions {
		block(conf)
	}
	for _, row := range person.Talks {
		if row == nil || row.Talk == nil || row.Conf == nil {
			continue
		}
		eb := block(row.Conf)
		if eb == nil {
			continue
		}
		if eb.SpeakerConf == nil {
			eb.SpeakerConf = &types.SpeakerConf{Speaker: person.Speaker}
		}
		proposal := &types.Proposal{
			ID:              row.Talk.ID,
			Title:           row.Talk.Name,
			Description:     row.Talk.Description,
			TalkType:        row.Talk.Type,
			Status:          row.Talk.Status,
			ScheduleFor:     row.Conf,
			DesiredDuration: talkDurationMinutes(row.Talk),
			ConfTalk: &types.ConfTalk{
				ID:            row.Talk.ID,
				Conf:          row.Conf,
				Clipart:       row.Talk.Clipart,
				Sched:         row.Talk.Sched,
				Venue:         row.Talk.Venue,
				GithubRepoURL: row.Talk.GithubRepoURL,
				SlidesURL:     row.Talk.SlidesURL,
			},
		}
		if row.Talk.YTLink != "" {
			proposal.Recording = &types.Recording{ID: row.Talk.RecordingID, YTLink: row.Talk.YTLink}
		}
		if proposal.Status == "" {
			proposal.Status = StatusAccepted
		}
		eb.SpeakerConf.Proposals = append(eb.SpeakerConf.Proposals, proposal)
	}

	blocks := make([]*EventBlock, 0, len(byTag))
	for _, eb := range byTag {
		if eb == nil || eb.Conf == nil {
			continue
		}
		if eb.SpeakerConf == nil {
			eb.Tickets = []*types.Registration{{ConfRef: eb.Conf.Ref, Type: types.TicketTypeGeneral}}
		}
		blocks = append(blocks, eb)
	}
	sort.SliceStable(blocks, func(i, j int) bool {
		return blocks[i].Conf.StartDate.After(blocks[j].Conf.StartDate)
	})
	return blocks
}

func talkDurationMinutes(talk *types.Talk) int {
	if talk == nil || talk.Sched == nil || talk.Sched.End == nil {
		return 0
	}
	return int(talk.Sched.End.Sub(talk.Sched.Start).Minutes())
}

func whoIsProfileEditURL(ctx *config.AppContext, r *http.Request, person *WhoIsPerson) string {
	if ctx == nil || r == nil || person == nil || person.Speaker == nil {
		return ""
	}
	id, err := auth.Resolve(r, ctx)
	if err != nil || id == nil || id.PersonID != person.Speaker.ID {
		return ""
	}
	return "/dashboard/profile"
}

func filterWhoIsPeople(people []*WhoIsPerson, query, topic, event string) []*WhoIsPerson {
	needle := strings.ToLower(strings.TrimSpace(query))
	topic = strings.ToLower(strings.TrimSpace(topic))
	event = strings.ToLower(strings.TrimSpace(event))
	if needle == "" && topic == "" && event == "" {
		return people
	}
	var filtered []*WhoIsPerson
	for _, person := range people {
		if whoIsPersonMatches(person, needle, topic, event) {
			filtered = append(filtered, person)
		}
	}
	return filtered
}

func whoIsPersonMatches(person *WhoIsPerson, needle, topic, event string) bool {
	if person == nil || person.Speaker == nil {
		return false
	}
	s := person.Speaker
	hay := []string{
		person.PublicID,
		s.Name,
		s.Company,
		s.Bio,
		s.Twitter.Handle,
		s.Github,
		s.Website,
	}
	for _, talk := range person.Talks {
		if talk == nil {
			continue
		}
		if talk.Talk != nil {
			hay = append(hay, talk.Talk.Name, talk.Talk.Description)
		}
		if talk.Conf != nil {
			hay = append(hay, talk.Conf.Tag, talk.Conf.Desc, talk.Conf.Location, talk.Conf.DateDesc)
		}
	}
	for _, project := range person.Projects {
		if project == nil || project.Project == nil {
			continue
		}
		hay = append(hay,
			project.Project.Title,
			project.Project.ShortDescription,
			project.Project.Description,
			strings.Join(project.Project.Tags, " "),
		)
		if project.Conf != nil {
			hay = append(hay, project.Conf.Tag, project.Conf.Desc, project.Conf.Location, project.Conf.DateDesc)
		}
	}
	haystack := strings.ToLower(strings.Join(hay, " "))
	if needle != "" && !strings.Contains(haystack, needle) {
		return false
	}
	if topic != "" && !strings.Contains(haystack, topic) {
		return false
	}
	if event != "" {
		if !whoIsPersonHasEvent(person, event) {
			return false
		}
	}
	return true
}

func whoIsPersonHasEvent(person *WhoIsPerson, event string) bool {
	if person == nil || event == "" {
		return false
	}
	for _, edition := range person.Editions {
		if edition != nil && strings.EqualFold(edition.Tag, event) {
			return true
		}
	}
	for _, talk := range person.Talks {
		if talk == nil || talk.Conf == nil {
			continue
		}
		if strings.EqualFold(talk.Conf.Tag, event) {
			return true
		}
	}
	for _, project := range person.Projects {
		if project != nil && project.Conf != nil && strings.EqualFold(project.Conf.Tag, event) {
			return true
		}
	}
	return false
}

func whoIsEventOptions(people []*WhoIsPerson) []*types.Conf {
	byTag := map[string]*types.Conf{}
	for _, person := range people {
		if person == nil {
			continue
		}
		for _, edition := range person.Editions {
			if edition != nil && edition.Tag != "" {
				byTag[edition.Tag] = edition
			}
		}
		for _, talk := range person.Talks {
			if talk == nil || talk.Conf == nil || talk.Conf.Tag == "" {
				continue
			}
			byTag[talk.Conf.Tag] = talk.Conf
		}
		for _, project := range person.Projects {
			if project != nil && project.Conf != nil && project.Conf.Tag != "" {
				byTag[project.Conf.Tag] = project.Conf
			}
		}
	}
	out := make([]*types.Conf, 0, len(byTag))
	for _, conf := range byTag {
		out = append(out, conf)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if !a.StartDate.IsZero() && !b.StartDate.IsZero() && !a.StartDate.Equal(b.StartDate) {
			return a.StartDate.After(b.StartDate)
		}
		return a.Tag > b.Tag
	})
	return out
}

func whoIsTotals(people []*WhoIsPerson) (int, int, int) {
	talks := map[string]bool{}
	projects := map[string]bool{}
	editions := map[string]bool{}
	for _, person := range people {
		if person == nil {
			continue
		}
		for _, edition := range person.Editions {
			if edition == nil || edition.Tag == "" {
				continue
			}
			editions[edition.Tag] = true
		}
		for _, talk := range person.Talks {
			if talk != nil && talk.Talk != nil && talk.Talk.ID != "" {
				talks[talk.Talk.ID] = true
			}
		}
		for _, project := range person.Projects {
			if project != nil && project.Project != nil && project.Project.ID != "" {
				projects[project.Project.ID] = true
			}
		}
	}
	return len(talks), len(projects), len(editions)
}

func buildWhoIsDirectory(ctx *config.AppContext) ([]*WhoIsPerson, error) {
	if ctx == nil {
		return nil, fmt.Errorf("application context is not configured")
	}
	ttl := time.Minute
	if ctx.Env != nil && ctx.Env.CacheTTLSec > 0 {
		ttl = time.Duration(ctx.Env.CacheTTLSec) * time.Second
	}

	// Hold the lock while refreshing so a crawler burst produces one database
	// refresh rather than many identical set-based refreshes.
	whoIsCache.Lock()
	defer whoIsCache.Unlock()
	if whoIsCache.app == ctx && time.Now().Before(whoIsCache.expires) {
		return whoIsCache.people, nil
	}

	profiles, err := getters.ListPublicProfiles(ctx)
	if err != nil {
		// Public profiles are archival data. During a brief database incident,
		// serving the last good snapshot is better than turning every crawler
		// and visitor into another pool waiter.
		if whoIsCache.app == ctx && whoIsCache.people != nil {
			if ctx.Err != nil {
				ctx.Err.Printf("/whois refresh failed; serving stale cache: %s", err)
			}
			whoIsCache.expires = time.Now().Add(30 * time.Second)
			return whoIsCache.people, nil
		}
		return nil, err
	}
	people := make([]*WhoIsPerson, 0, len(profiles))
	for _, profile := range profiles {
		if profile == nil || profile.Speaker == nil {
			continue
		}
		person := &WhoIsPerson{
			Speaker:  profile.Speaker,
			Editions: profile.Editions,
			Talks:    make([]*WhoIsTalk, 0, len(profile.Talks)),
			Projects: make([]*WhoIsProject, 0, len(profile.Projects)),
		}
		for _, row := range profile.Talks {
			if row != nil && row.Talk != nil {
				person.Talks = append(person.Talks, &WhoIsTalk{Talk: row.Talk, Conf: row.Conf})
			}
		}
		for _, row := range profile.Projects {
			if row == nil || row.Project == nil || row.Conf == nil {
				continue
			}
			project := &WhoIsProject{
				Project: row.Project,
				Conf:    row.Conf,
				Awards:  row.Awards,
				URL:     "/" + row.Conf.Tag + "/hackathon/projects/" + row.Project.ID,
				Members: make([]*WhoIsProjectMember, 0, len(row.Members)),
			}
			for _, member := range row.Members {
				if member != nil {
					project.Members = append(project.Members, &WhoIsProjectMember{Member: member})
				}
			}
			person.Projects = append(person.Projects, project)
		}
		sortWhoIsTalks(person.Talks)
		people = append(people, person)
	}
	sort.Slice(people, func(i, j int) bool {
		a := strings.ToLower(people[i].Speaker.Name)
		b := strings.ToLower(people[j].Speaker.Name)
		if a == b {
			return people[i].Speaker.ID < people[j].Speaker.ID
		}
		return a < b
	})
	publicIDs := assignWhoIsPublicIDs(people)
	assignWhoIsProjectMemberPublicIDs(people)
	whoIsCache.app = ctx
	whoIsCache.people = people
	whoIsCache.publicIDs = publicIDs
	whoIsCache.expires = time.Now().Add(ttl)
	return people, nil
}

func assignWhoIsProjectMemberPublicIDs(people []*WhoIsPerson) {
	publicIDs := make(map[string]string, len(people))
	for _, person := range people {
		if person != nil && person.Speaker != nil {
			publicIDs[person.Speaker.ID] = person.PublicID
		}
	}
	for _, person := range people {
		if person == nil {
			continue
		}
		for _, project := range person.Projects {
			if project == nil {
				continue
			}
			for _, member := range project.Members {
				if member != nil && member.Member != nil {
					member.PublicID = publicIDs[member.Member.PersonID]
				}
			}
		}
	}
}

func invalidateWhoIsDirectoryCache() {
	whoIsCache.Lock()
	// Discard stale personal data as well as expiring the cache.
	whoIsCache.people = nil
	whoIsCache.publicIDs = nil
	whoIsCache.expires = time.Time{}
	whoIsCache.Unlock()
}

func sortWhoIsTalks(talks []*WhoIsTalk) {
	sort.Slice(talks, func(i, j int) bool {
		a, b := talks[i], talks[j]
		at, aok := whoIsTalkTime(a)
		bt, bok := whoIsTalkTime(b)
		if aok && bok && !at.Equal(bt) {
			return at.After(bt)
		}
		if aok != bok {
			return aok
		}
		an, bn := "", ""
		if a != nil && a.Talk != nil {
			an = strings.ToLower(a.Talk.Name)
		}
		if b != nil && b.Talk != nil {
			bn = strings.ToLower(b.Talk.Name)
		}
		return an < bn
	})
}

func whoIsTalkTime(row *WhoIsTalk) (time.Time, bool) {
	if row != nil && row.Talk != nil && row.Talk.Sched != nil {
		return row.Talk.Sched.Start, true
	}
	if row != nil && row.Conf != nil && !row.Conf.StartDate.IsZero() {
		return row.Conf.StartDate, true
	}
	return time.Time{}, false
}

func assignWhoIsPublicIDs(people []*WhoIsPerson) map[string]string {
	speakers := make([]*types.Speaker, 0, len(people))
	for _, person := range people {
		if person == nil || person.Speaker == nil {
			continue
		}
		speakers = append(speakers, person.Speaker)
	}
	publicIDs := publicid.AssignSpeakers(speakers)
	for _, person := range people {
		if person == nil || person.Speaker == nil {
			continue
		}
		person.PublicID = publicIDs[person.Speaker.ID]
	}
	return publicIDs
}

func resolvedWhoIsPublicID(ctx *config.AppContext, speaker *types.Speaker) (string, bool) {
	if ctx == nil || speaker == nil || strings.TrimSpace(speaker.ID) == "" {
		return "", false
	}
	if _, err := buildWhoIsDirectory(ctx); err != nil {
		return "", false
	}
	whoIsCache.Lock()
	defer whoIsCache.Unlock()
	if whoIsCache.app != ctx {
		return "", false
	}
	slug, ok := whoIsCache.publicIDs[speaker.ID]
	return slug, ok && slug != ""
}

func whoIsPublicPath(ctx *config.AppContext, speaker *types.Speaker) string {
	if speaker == nil || speaker.IsDeletedAccount {
		return ""
	}
	if slug, ok := resolvedWhoIsPublicID(ctx, speaker); ok {
		return "/whois/" + url.PathEscape(slug)
	}
	return "/whois?q=" + url.QueryEscape(strings.TrimSpace(speaker.Name))
}

func publicSpeakerSlug(speaker *types.Speaker) string {
	return publicid.SpeakerSlug(speaker)
}

func profileHandleForSlug(raw string, host string) string {
	return publicid.ProfileHandle(raw, host)
}

func slugifyPublicID(raw string) string {
	return publicid.Slug(raw)
}

// acceptedSpeakersForConf returns the deduped speaker list for the
// conf page's "Who's Coming" section. Unions two sources so the list
// is complete even when one side is sparsely populated:
//
//  1. Speakers attached to ConfTalk-backed Talks for this conf with
//     Proposal.Status == Accepted/Scheduled. This is the source the
//     previous filterSpeakers used and remains the primary feed for
//     events whose Proposal rows don't have ScheduleFor set
//     (older confs / hand-entered ConfTalks pre-dating the
//     proposal-flow).
//
//  2. Accepted/Scheduled Proposals whose ScheduleFor.Tag matches
//     this conf. Picks up speakers attached to a freshly-Accepted
//     proposal whose ConfTalk hasn't been provisioned yet (accept
//     pipeline failure, status flipped manually in Notion, etc).
//
// Any status other than Accepted/Scheduled is filtered out (Applied
// / InReview / Waitlisted / Invited / WeDecline / TheyDecline /
// Rejected). Speaker views get Company / OrgLogo overlaid from the
// per-conf SpeakerConf row so templates referencing Speaker.Company
// render the conf-specific affiliation rather than the stale top-
// level Speaker.Company.
func acceptedSpeakersForConf(ctx *config.AppContext, conf *types.Conf, talks []*types.Talk) types.Speakers {
	var speakers types.Speakers
	seen := make(map[string]bool)
	if conf == nil {
		return speakers
	}

	// Source 1: speakers from ConfTalk-backed Talks (the existing
	// pipeline). Talks already carry conf-overlaid Speaker views
	// from talkFromConfTalk, so we just dedupe and append.
	for _, talk := range talks {
		if talk == nil {
			continue
		}
		if talk.Status != StatusAccepted && talk.Status != "Scheduled" {
			continue
		}
		for _, sp := range talk.Speakers {
			if sp == nil || seen[sp.ID] {
				continue
			}
			seen[sp.ID] = true
			speakers = append(speakers, sp)
		}
	}

	// Source 2: Accepted/Scheduled proposals scheduled for this conf.
	// Best-effort — if the scoped proposal read errors we still
	// return the talks-derived list rather than blanking the page.
	//
	// Proposals only have SpeakerConfRefs (raw page IDs) — the
	// Speakers []*SpeakerConf slice is populated only by callers that
	// run resolveProposalSpeakers (e.g. LoadTalksFromConfTalks). Walk
	// the refs directly via the SpeakerConf cache so this works on
	// proposals that haven't been provisioned a ConfTalk yet (which
	// is exactly the case this source is meant to catch).
	proposals, err := getters.ListProposalsForConf(ctx, conf.Ref)
	if err != nil {
		ctx.Err.Printf("acceptedSpeakersForConf %s proposals: %s", conf.Tag, err)
		return speakers
	}
	proposalMap := make(map[string]*types.Proposal, len(proposals))
	var speakerConfIDs []string
	for _, p := range proposals {
		if p == nil {
			continue
		}
		if p.Status != StatusAccepted && p.Status != "Scheduled" {
			continue
		}
		proposalMap[p.ID] = p
		speakerConfIDs = append(speakerConfIDs, p.SpeakerConfRefs...)
	}
	allSpeakers, err := getters.ListSpeakers(ctx)
	if err != nil {
		ctx.Err.Printf("acceptedSpeakersForConf %s speakers: %s", conf.Tag, err)
		return speakers
	}
	speakerMap := make(map[string]*types.Speaker, len(allSpeakers))
	for _, speaker := range allSpeakers {
		if speaker != nil {
			speakerMap[speaker.ID] = speaker
		}
	}
	speakerConfs, err := getters.ListSpeakerConfsByIDs(ctx, speakerConfIDs, speakerMap, proposalMap)
	if err != nil {
		ctx.Err.Printf("acceptedSpeakersForConf %s speakerconfs: %s", conf.Tag, err)
		return speakers
	}
	for _, sc := range speakerConfs {
		if sc == nil || sc.Speaker == nil {
			continue
		}
		for _, p := range sc.Proposals {
			if p == nil || p.ScheduleFor == nil || p.ScheduleFor.Tag != conf.Tag {
				continue
			}
			if seen[sc.Speaker.ID] {
				break
			}
			seen[sc.Speaker.ID] = true
			view := *sc.Speaker
			view.Company = sc.Company
			view.OrgLogo = sc.OrgPhoto
			speakers = append(speakers, &view)
			break
		}
	}
	return speakers
}

type featuredSpeakerCandidate struct {
	rank    int
	speaker *types.Speaker
}

func splitFeaturedSpeakersForConf(ctx *config.AppContext, conf *types.Conf, speakers types.Speakers) ([]*types.Speaker, []*types.Speaker) {
	if conf == nil {
		return splitFeaturedSpeakersFallback(speakers)
	}
	confTag := conf.Tag
	speakerByID := make(map[string]*types.Speaker, len(speakers))
	for _, speaker := range speakers {
		if speaker != nil {
			speakerByID[speaker.ID] = speaker
		}
	}

	proposals, err := getters.ListProposalsForConf(ctx, conf.Ref)
	if err != nil {
		ctx.Err.Printf("splitFeaturedSpeakersForConf %s proposals: %s", confTag, err)
		return splitFeaturedSpeakersFallback(speakers)
	}
	proposalMap := make(map[string]*types.Proposal, len(proposals))
	var speakerConfIDs []string
	for _, proposal := range proposals {
		if proposal != nil {
			proposalMap[proposal.ID] = proposal
			speakerConfIDs = append(speakerConfIDs, proposal.SpeakerConfRefs...)
		}
	}
	speakerConfs, err := getters.ListSpeakerConfsByIDs(ctx, speakerConfIDs, speakerByID, proposalMap)
	if err != nil {
		ctx.Err.Printf("splitFeaturedSpeakersForConf %s speakerconfs: %s", confTag, err)
		return splitFeaturedSpeakersFallback(speakers)
	}
	speakerConfByID := make(map[string]*types.SpeakerConf, len(speakerConfs))
	for _, speakerConf := range speakerConfs {
		if speakerConf != nil {
			speakerConfByID[speakerConf.ID] = speakerConf
		}
	}

	seenFeatured := map[string]bool{}
	var candidates []featuredSpeakerCandidate
	for _, proposal := range proposals {
		if proposal == nil {
			continue
		}
		if proposal.Status != StatusAccepted && proposal.Status != StatusScheduled {
			continue
		}
		if proposal.ScheduleFor == nil || proposal.ScheduleFor.Tag != confTag {
			continue
		}
		for _, ref := range proposal.SpeakerConfRefs {
			sc := speakerConfByID[ref]
			if sc == nil || sc.Speaker == nil || sc.FeaturedRank <= 0 || sc.FeaturedRank > 6 {
				continue
			}
			if seenFeatured[sc.Speaker.ID] {
				continue
			}
			base := speakerByID[sc.Speaker.ID]
			if base == nil {
				base = sc.Speaker
			}
			view := *base
			if sc.Company != "" {
				view.Company = sc.Company
			}
			if sc.OrgPhoto != "" {
				view.OrgLogo = sc.OrgPhoto
			}
			view.FeaturedTalkTitle = strings.TrimSpace(proposal.Title)
			seenFeatured[sc.Speaker.ID] = true
			candidates = append(candidates, featuredSpeakerCandidate{
				rank:    sc.FeaturedRank,
				speaker: &view,
			})
		}
	}

	if len(candidates) == 0 {
		return splitFeaturedSpeakersFallback(speakers)
	}

	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].rank != candidates[j].rank {
			return candidates[i].rank < candidates[j].rank
		}
		return strings.ToLower(candidates[i].speaker.Name) < strings.ToLower(candidates[j].speaker.Name)
	})
	if len(candidates) > 6 {
		candidates = candidates[:6]
	}

	featuredIDs := map[string]bool{}
	featured := make([]*types.Speaker, 0, len(candidates))
	for _, candidate := range candidates {
		if candidate.speaker == nil {
			continue
		}
		featuredIDs[candidate.speaker.ID] = true
		featured = append(featured, candidate.speaker)
	}

	community := make([]*types.Speaker, 0, len(speakers)-len(featured))
	for _, speaker := range speakers {
		if speaker == nil || featuredIDs[speaker.ID] {
			continue
		}
		community = append(community, speaker)
	}
	return featured, community
}

func splitFeaturedSpeakersFallback(speakers types.Speakers) ([]*types.Speaker, []*types.Speaker) {
	const fallbackFeaturedCount = 6
	if len(speakers) <= fallbackFeaturedCount {
		return append([]*types.Speaker(nil), speakers...), nil
	}
	return append([]*types.Speaker(nil), speakers[:fallbackFeaturedCount]...), append([]*types.Speaker(nil), speakers[fallbackFeaturedCount:]...)
}

func RenderTalks(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	conf, err := helpers.FindConf(r, ctx)
	if err != nil {
		handle404(w, r, ctx)
		return
	}

	allTalks, err := getters.GetTalksFor(ctx, conf.Tag)
	if err != nil {
		http.Error(w, "Unable to load page, please try again later", http.StatusInternalServerError)
		ctx.Err.Printf("Unable to fetch talks: %s", err.Error())
		return
	}

	// Page renders every approved talk — Accepted (admin draft) and
	// Scheduled (cal invite sent). Declined/Rejected variants drop
	// off so retracted talks don't linger on the public list.
	var talks types.TalkTime
	for _, t := range allTalks {
		if t == nil {
			continue
		}
		if t.Status == StatusAccepted || t.Status == StatusScheduled {
			talks = append(talks, t)
		}
	}

	var evSpeakers types.Speakers
	evSpeakers = acceptedSpeakersForConf(ctx, conf, talks)

	sort.Sort(talks)
	sort.Sort(evSpeakers)

	confCopy := *conf
	confCopy.HasAgenda = anyScheduledTalk(&confCopy, allTalks)
	conf = &confCopy

	err = ctx.TemplateCache.ExecuteTemplate(w, "sched.tmpl", &ConfPage{
		Talks:         talks,
		EventSpeakers: evSpeakers,
		Conf:          conf,
		Year:          helpers.CurrentYear(),
	})
	if err != nil {
		http.Error(w, "Unable to load page, please try again later", http.StatusInternalServerError)
		ctx.Err.Printf("/%s/talks ExecuteTemplate failed ! %s", conf.Tag, err.Error())
		return
	}
}

func RenderConfSuccess(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	w.Header().Set("Cache-Control", "private, no-store")
	conf, err := helpers.FindConf(r, ctx)
	if err != nil {
		handle404(w, r, ctx)
		return
	}
	attendee := completedTicketDetails(ctx, r, conf)
	if r.URL.Query().Get("check_details") == "1" {
		detailsURL := ""
		if attendee != nil {
			destination := *r.URL
			query := destination.Query()
			query.Del("check_details")
			destination.RawQuery = query.Encode()
			detailsURL = destination.RequestURI()
		}
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"details_url": detailsURL})
		return
	}
	if attendee != nil {
		ctx.Session.Remove(r.Context(), discountSessionKey(conf.Tag))
		ctx.Session.Remove(r.Context(), affiliateSessionKey(conf.Tag))
		w.Header().Set("Cache-Control", "private, no-store")
		renderTicketAttendeeDetails(w, r, ctx, attendee)
		return
	}
	if r.Method == http.MethodPost {
		http.Error(w, "Checkout session expired. Open ticket details from your dashboard or ticket email.", http.StatusForbidden)
		return
	}

	// Clear the stashed discount + silent-affiliate codes now that
	// the visitor has completed checkout — otherwise a subsequent
	// ticket purchase from the same browser session would silently
	// re-apply the code, even if the original link's owner only
	// intended one use. Per-conf, so other confs' stashed codes
	// stay put.
	ctx.Session.Remove(r.Context(), discountSessionKey(conf.Tag))
	ctx.Session.Remove(r.Context(), affiliateSessionKey(conf.Tag))
	var ticket *types.Registration
	sponsored := false
	attachQR := func(reg *types.Registration) *types.Registration {
		if reg == nil || reg.Revoked || reg.ConfRef != conf.Ref {
			return nil
		}
		if types.IsSponsoredTicketType(reg.Type) {
			sponsored = true
			return nil
		}
		if reg.QRCodeURI == "" {
			qr, err := ticketQRCodeURI(ctx, reg.RefID)
			if err != nil {
				ctx.Err.Printf("/%s/success ticket qr %s: %s", conf.Tag, reg.RefID, err)
			} else {
				reg.QRCodeURI = qr
			}
		}
		return reg
	}

	checkoutID := strings.TrimSpace(r.URL.Query().Get("session_id"))
	if checkoutID != "" {
		regs, err := getters.ListRegistrationsByCheckoutID(ctx, checkoutID)
		if err != nil {
			ctx.Err.Printf("/%s/success checkout lookup %s: %s", conf.Tag, checkoutID, err)
		}
		for _, reg := range regs {
			if ticket = attachQR(reg); ticket != nil {
				break
			}
		}
	}

	email := ctx.Session.GetString(r.Context(), checkoutEmailSessionKey(conf.Tag))
	if ticket == nil && email != "" {
		regs, err := getters.ListRegistrationsByEmail(ctx, email)
		if err != nil {
			ctx.Err.Printf("/%s/success ticket lookup %s: %s", conf.Tag, email, err)
		}
		for _, reg := range regs {
			if ticket = attachQR(reg); ticket != nil {
				break
			}
		}
	}
	if ticket != nil {
		ctx.Session.Remove(r.Context(), checkoutEmailSessionKey(conf.Tag))
	}

	err = renderCheckout(w, r, ctx, "success.tmpl", &SuccessPage{
		AttendeeDetailsPending: getters.TicketReservationAwaitingConfirmation(ctx, ctx.Session.GetString(r.Context(), ticketDetailsReservationKey(conf.Tag)), conf.Ref),
		HasAddOns:              ctx.Session.GetBool(r.Context(), checkoutAddOnsSessionKey(conf.Tag)),
		Conf:                   conf,
		Ticket:                 ticket,
		Sponsored:              sponsored,
		Year:                   helpers.CurrentYear(),
	}, conf)
	if err != nil {
		http.Error(w, "Unable to load page, please try again later", http.StatusInternalServerError)
		ctx.Err.Printf("/%s/success ExecuteTemplate failed ! %s", conf.Tag, err.Error())
		return
	}
}

func RenderSpeakers(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	confs := listConfs(w, ctx)
	err := ctx.TemplateCache.ExecuteTemplate(w, "embeds/speaker_select.tmpl", &VolunteerPage{
		Confs: confs,
		Year:  helpers.CurrentYear(),
	})

	if err != nil {
		http.Error(w, "Unable to load page, please try again later", http.StatusInternalServerError)
		ctx.Err.Printf("/speakers ExecuteTemplate failed ! %s", err.Error())
		return
	}
}

func contentTypeFromFilename(filename string) string {
	ext := filepath.Ext(filename) // e.g., ".png"
	mimeType := mime.TypeByExtension(ext)
	if mimeType == "" {
		return "application/octet-stream" // fallback
	}
	return mimeType
}

func processFileUpload(ctx *config.AppContext, r *http.Request, field string) (string, error) {
	file, handler, err := r.FormFile(field)
	if err != nil {
		return "", err
	}
	defer file.Close()

	// Read the file data
	fileData, err := ioutil.ReadAll(file)
	if err != nil {
		return "", err
	}

	filename := handler.Filename
	contentType := contentTypeFromFilename(filename)

	return getters.UploadFile(ctx, contentType, filename, fileData)
}

// readMultipartFile reads a single named file from a multipart form and
// returns its bytes + content type + lowercase file extension. It does not
// upload anywhere — caller decides what to do with the bytes. Returns
// http.ErrMissingFile when the field is absent (typical for optional
// uploads).
func readMultipartFile(r *http.Request, field string) (raw []byte, contentType string, ext string, err error) {
	return readMultipartImageFile(r, field, false)
}

func readMultipartPresentationFile(r *http.Request, field string) (raw []byte, contentType string, ext string, err error) {
	file, handler, err := r.FormFile(field)
	if err != nil {
		return nil, "", "", err
	}
	defer file.Close()
	raw, err = ioutil.ReadAll(io.LimitReader(file, maxPresentationBytes+1))
	if err != nil {
		return nil, "", "", err
	}
	if int64(len(raw)) > maxPresentationBytes {
		return nil, "", "", errUploadTooLarge
	}
	if len(raw) == 0 {
		return nil, "", "", errors.New("empty upload")
	}
	ext = strings.ToLower(filepath.Ext(handler.Filename))
	switch ext {
	case ".pdf":
		contentType = "application/pdf"
	case ".ppt":
		contentType = "application/vnd.ms-powerpoint"
	case ".pptx":
		contentType = "application/vnd.openxmlformats-officedocument.presentationml.presentation"
	case ".key":
		contentType = "application/vnd.apple.keynote"
	case ".odp":
		contentType = "application/vnd.oasis.opendocument.presentation"
	default:
		return nil, "", "", errors.New("unsupported presentation type")
	}
	return raw, contentType, ext, nil
}

func readMultipartLogoFile(r *http.Request, field string) (raw []byte, contentType string, ext string, err error) {
	return readMultipartImageFile(r, field, true)
}

func readMultipartImageFile(r *http.Request, field string, allowSVG bool) (raw []byte, contentType string, ext string, err error) {
	file, handler, err := r.FormFile(field)
	if err != nil {
		return nil, "", "", err
	}
	defer file.Close()
	raw, err = ioutil.ReadAll(io.LimitReader(file, maxUploadFileBytes+1))
	if err != nil {
		return nil, "", "", err
	}
	if int64(len(raw)) > maxUploadFileBytes {
		return nil, "", "", errUploadTooLarge
	}
	if len(raw) == 0 {
		return nil, "", "", errors.New("empty upload")
	}
	filename := handler.Filename
	contentType = detectedImageContentType(raw, filename, allowSVG)
	if contentType == "" {
		return nil, "", "", errors.New("unsupported image type")
	}
	ext = strings.ToLower(filepath.Ext(filename))
	if ext == "" || contentTypeFromFilename(filename) != contentType {
		ext = extForImageContentType(contentType)
	}
	return raw, contentType, ext, nil
}

func detectedImageContentType(raw []byte, filename string, allowSVG bool) string {
	detected := http.DetectContentType(raw)
	if allowedUploadImageType(detected) {
		return detected
	}
	if strings.EqualFold(filepath.Ext(filename), ".avif") && isAVIF(raw) {
		return "image/avif"
	}
	if allowSVG && strings.EqualFold(filepath.Ext(filename), ".svg") && isSVG(raw) {
		return "image/svg+xml"
	}
	return ""
}

func isAVIF(raw []byte) bool {
	if len(raw) < 12 || string(raw[4:8]) != "ftyp" {
		return false
	}
	for i := 8; i+4 <= len(raw); i += 4 {
		brand := string(raw[i : i+4])
		if brand == "avif" || brand == "avis" {
			return true
		}
	}
	return false
}

func allowedUploadImageType(contentType string) bool {
	switch strings.ToLower(strings.TrimSpace(contentType)) {
	case "image/png", "image/jpeg", "image/gif", "image/webp", "image/avif", "image/svg+xml":
		return true
	default:
		return false
	}
}

func instagramURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}

	lower := strings.ToLower(raw)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		return raw
	}

	raw = strings.TrimPrefix(raw, "@")
	raw = strings.TrimSpace(raw)
	raw = strings.TrimPrefix(raw, "/")
	if raw == "" {
		return ""
	}

	for _, prefix := range []string{"www.instagram.com/", "instagram.com/"} {
		if strings.HasPrefix(strings.ToLower(raw), prefix) {
			raw = raw[len(prefix):]
			break
		}
	}
	raw = strings.TrimPrefix(raw, "@")
	raw = strings.TrimPrefix(raw, "/")
	if raw == "" {
		return ""
	}

	return "https://www.instagram.com/" + raw
}

func profileURL(raw string, hostPath string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	lower := strings.ToLower(raw)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		return raw
	}
	raw = strings.TrimPrefix(raw, "@")
	raw = strings.Trim(raw, " /")
	if raw == "" {
		return ""
	}
	hostPath = strings.Trim(hostPath, "/")
	prefixes := []string{hostPath + "/", "www." + hostPath + "/"}
	if slash := strings.Index(hostPath, "/"); slash > 0 {
		host := hostPath[:slash]
		prefixes = append(prefixes, host+"/", "www."+host+"/")
	}
	for _, prefix := range prefixes {
		if strings.HasPrefix(strings.ToLower(raw), prefix) {
			raw = strings.Trim(raw[len(prefix):], " /")
			break
		}
	}
	if raw == "" {
		return ""
	}
	return "https://" + hostPath + "/" + raw
}

func websiteURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	lower := strings.ToLower(raw)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		return raw
	}
	return "https://" + strings.TrimLeft(raw, "/")
}

func isSVG(raw []byte) bool {
	s := bytes.TrimSpace(raw)
	s = bytes.TrimPrefix(s, []byte{0xef, 0xbb, 0xbf})
	lower := bytes.ToLower(s)
	if bytes.Contains(lower, []byte("<script")) ||
		bytes.Contains(lower, []byte("javascript:")) ||
		bytes.Contains(lower, []byte(" onload=")) {
		return false
	}
	return bytes.HasPrefix(lower, []byte("<svg")) ||
		bytes.HasPrefix(lower, []byte("<?xml")) && bytes.Contains(lower[:min(len(lower), 512)], []byte("<svg"))
}

func extForImageContentType(contentType string) string {
	switch strings.ToLower(contentType) {
	case "image/png":
		return ".png"
	case "image/gif":
		return ".gif"
	case "image/webp":
		return ".webp"
	case "image/avif":
		return ".avif"
	case "image/svg+xml":
		return ".svg"
	default:
		return ".jpg"
	}
}

// uploadSpeakerPic uploads PicFile (returning the stored file ID) and also
// returns the raw bytes + content type + extension so the caller can mirror
// the original to Spaces and generate AVIF derivatives.
func uploadSpeakerPic(ctx *config.AppContext, r *http.Request) (fileID string, raw []byte, contentType string, ext string, err error) {
	file, handler, err := r.FormFile("PicFile")
	if err != nil {
		return "", nil, "", "", err
	}
	defer file.Close()

	raw, err = ioutil.ReadAll(file)
	if err != nil {
		return "", nil, "", "", err
	}

	filename := handler.Filename
	contentType = contentTypeFromFilename(filename)
	ext = strings.ToLower(filepath.Ext(filename))
	if ext == "" {
		ext = ".jpg"
	}

	fileID, err = getters.UploadFile(ctx, contentType, filename, raw)
	return fileID, raw, contentType, ext, err
}

func RenderSpeakerConf(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	conf, err := helpers.FindConf(r, ctx)
	if err != nil {
		handle404(w, r, ctx)
		return
	}

	if !conf.Active {
		handle404(w, r, ctx)
		return
	}

	if !conf.TalksOpen() {
		dueDate := conf.TalksDueLabel()
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusGone)
			w.Write([]byte(helpers.ErrSpeakerApp("Talk applications closed on " + dueDate + ".")))
			return
		}
		w.WriteHeader(http.StatusGone)
		if err := ctx.TemplateCache.ExecuteTemplate(w, "embeds/talk_closed.tmpl", &SpeakerPage{
			Conf: conf, DueDate: dueDate, Year: helpers.CurrentYear(),
		}); err != nil {
			ctx.Err.Printf("/talk/%s closed template: %s", conf.Tag, err)
		}
		return
	}

	confs := listConfs(w, ctx)

	switch r.Method {
	case http.MethodGet:

		// Optional magic-link auth — when present and valid, pre-fill the
		// form with the speaker's existing data so they don't re-type
		// contact info / pfp / shirt size / etc.
		var knownSpeaker *types.Speaker
		var encodedHMAC, encodedEmail string
		var subscribed, returning bool
		if email, h, err := validateVolEmail(r, ctx); err == nil {
			encodedHMAC = h
			encodedEmail = r.URL.Query().Get("em")
			person, lerr := getters.GetPersonByEmail(ctx, email)
			if lerr == nil {
				knownSpeaker = person
			}
			// Best-effort lookups: failures just leave the
			// checkbox visible. The form still works.
			if s, err := getters.IsSubscribedTo(ctx, email, "newsletter"); err == nil {
				subscribed = s
			}
			if reg, err := getters.EmailHasRegistration(ctx, email); err == nil {
				returning = reg
			}
		}

		daylist := conf.DaysList("days-", true)
		err = ctx.TemplateCache.ExecuteTemplate(w, "embeds/talk.tmpl", &SpeakerPage{
			Conf:                   conf,
			Confs:                  confs,
			ConfItems:              helpers.GetOtherConfs(confs, *conf),
			DueDate:                conf.TalksDueLabel(),
			DaysList:               daylist[1:],
			RSVPFor:                daylist[0].ItemDesc,
			PresentationType:       helpers.GetPresentationTypes(),
			RecordingOptions:       helpers.GetRecordingOptions(),
			KnownSpeaker:           knownSpeaker,
			HMAC:                   encodedHMAC,
			Email:                  encodedEmail,
			IsNewsletterSubscriber: subscribed,
			IsReturningAttendee:    returning,
			ReturnToDashboard:      r.URL.Query().Get("from") == "dashboard",
			Year:                   helpers.CurrentYear(),
		})

		if err != nil {
			http.Error(w, "Unable to load page, please try again later", http.StatusInternalServerError)
			ctx.Err.Printf("/volunteer/%s ExecuteTemplate failed ! %s", conf.Tag, err.Error())
			return
		}
		return
	case http.MethodPost:
		limitRequestBody(w, r, maxMultipartBodyBytes)
		err = r.ParseMultipartForm(maxUploadFileBytes)
		if err != nil {
			ctx.Err.Printf("/talk/{conf} unable to parse multipart form %s", err)
			w.Write([]byte(helpers.ErrSpeakerApp("Error parsing form.")))
			return
		}

		dec := newFormDecoder()
		var talkapp types.TalkApp
		err = dec.Decode(&talkapp, r.PostForm)
		if err != nil {
			ctx.Err.Printf("/speaker/{conf} unable to decode form %s", err)
			w.Write([]byte(helpers.ErrSpeakerApp("Unable to register you: form parsing error")))
			return
		}
		trimTalkApp(&talkapp)

		/* ten divided by two is five */
		if talkapp.Captcha != 5 {
			w.Write([]byte(helpers.ErrSpeakerApp("Incorrect captcha. The answer is 5.")))
			return
		}

		talkapp.ParseAvailability("days-", r.PostForm)
		dinneropt := r.PostForm.Get("DinnerOpt")
		talkapp.DinnerRSVP = dinneropt == "Yes"
		talkapp.OtherEvents = helpers.ParseFormConfs("conf-", r.PostForm, confs)

		/* Read PicFile bytes (no Notion upload — cropped JPEG goes
		   only to Spaces). Optional for returning speakers — when
		   the form was rendered with KnownSpeaker, the upload field
		   is hidden and Submit will keep the existing Photo. */
		picRaw, picContentType, picExt, err := readMultipartFile(r, "PicFile")
		hasNewPic := err == nil && len(picRaw) > 0
		if err != nil && err != http.ErrMissingFile {
			ctx.Err.Printf("/talk/{conf} unable to read speaker profile pic %s", err)
			w.Write([]byte(helpers.ErrSpeakerApp("Error uploading pfp.")))
			return
		}
		if hasNewPic {
			picShortID := imgproc.ShortID(picRaw)
			talkapp.NormPhoto = picShortID + picExt
		}

		/* Read OrgLogoFile if present (optional). */
		logoRaw, logoContentType, logoExt, logoErr := readMultipartLogoFile(r, "OrgLogoFile")
		hasLogo := logoErr == nil && len(logoRaw) > 0
		if logoErr != nil && logoErr != http.ErrMissingFile {
			ctx.Err.Printf("/talk/{conf} unable to read org logo %s", logoErr)
			w.Write([]byte(helpers.ErrSpeakerApp("Error uploading org logo.")))
			return
		}
		if hasLogo {
			logoShortID := imgproc.ShortID(logoRaw)
			talkapp.OrgLogo = logoShortID + logoExt
		}

		if talkapp.ScheduleFor == nil {
			talkapp.ScheduleFor = conf
		}

		ctx.Infos.Printf("parsed talkapp: %v", talkapp)

		var pendingInvitation *types.Proposal
		if identity, resolveErr := auth.Resolve(r, ctx); resolveErr == nil && identity != nil {
			if submittedPerson, personErr := getters.GetPersonByEmail(ctx, talkapp.Email); personErr == nil && submittedPerson != nil && submittedPerson.ID == identity.PersonID {
				pendingInvitation, err = getters.GetPendingDirectSpeakerInvitation(ctx, identity.PersonID, conf.Ref)
				if err != nil {
					ctx.Err.Printf("/talk/%s pending direct invitation lookup failed: %s", conf.Tag, err)
					w.Write([]byte(helpers.ErrSpeakerApp("Unable to check your speaker invitation.")))
					return
				}
			}
		}

		claimedInvitation := pendingInvitation != nil
		var submitResult SubmitResult
		if claimedInvitation {
			submitResult, err = newSubmitPipeline(ctx).JoinProposal(&talkapp, pendingInvitation.ID)
			if err == nil {
				dur := durationFromPresType(talkapp.PresType)
				err = getters.UpdateProposal(ctx, pendingInvitation.ID, getters.ProposalInput{
					Title: talkapp.TalkTitle, Description: talkapp.Description, Setup: talkapp.Setup,
					Comments: talkapp.Comments, TalkType: mapPresTypeToTalkType(talkapp.PresType),
					DesiredDuration: dur, AvailDuration: dur,
				})
			}
		} else {
			submitResult, err = newSubmitPipeline(ctx).Submit(&talkapp)
		}
		if err != nil {
			ctx.Err.Printf("/talk/{conf} submit pipeline failed %s", err)
			if errors.Is(err, ErrDuplicateSpeakerEmail) {
				w.Write([]byte(helpers.ErrSpeakerApp("That email already has multiple speaker records — please contact us to resolve.")))
			} else {
				w.Write([]byte(helpers.ErrSpeakerApp("Unable to register you.")))
			}
			return
		}

		/* Mirror photo to Spaces — fire-and-forget so we don't block
		   the user behind ffmpeg encodes. Skip when no new pic. */
		if hasNewPic {
			go newPhotoPipeline(ctx).mirrorPicToSpaces(picRaw, picContentType, picExt)
		}
		if hasLogo {
			go newPhotoPipeline(ctx).mirrorOrgLogoToSpaces(logoRaw, logoContentType, logoExt)
		}

		/* Subscribe the applicant to the talkapp + per-conf
		   talkapp lists (and the general newsletter when they
		   opted in). We bypass NewSubs here so the
		   subscription is recorded without firing the legacy
		   list-welcome missives — the OnlyFor "talkapp"
		   letter below is what they actually get. */
		newslist := missives.MakeApplicationSublist(conf.Tag, "talkapp", talkapp.Subscribe)
		if _, err := getters.SubscribeEmailList(ctx, talkapp.Email, newslist); err != nil {
			ctx.Err.Printf("!!! Unable to subscribe to newsletter %s: %v", err, talkapp)
		}

		if claimedInvitation {
			acceptRes, acceptErr := newAcceptPipeline(ctx).AcceptProposal(pendingInvitation.ID)
			if acceptErr != nil {
				ctx.Err.Printf("/talk/%s claim direct invitation failed: %s", conf.Tag, acceptErr)
				w.Write([]byte(helpers.ErrSpeakerApp("Your details were saved, but the invitation could not be accepted. Please try again from your dashboard.")))
				return
			}
			if !acceptRes.AlreadyAccepted {
				pendingInvitation.Title = talkapp.TalkTitle
				pendingInvitation.Description = talkapp.Description
				pendingInvitation.Setup = talkapp.Setup
				pendingInvitation.TalkType = mapPresTypeToTalkType(talkapp.PresType)
				fanoutAcceptedProposal(ctx, pendingInvitation, conf)
			}
		} else {
			/* Send the application-received ack via the OnlyFor
			   "talkapp" letter. */
			sendTalkAppLetter(ctx, conf, submitResult, talkapp.Email)
		}

		/* When the form was opened from the dashboard, bounce the user
		   back to the dashboard rather than dropping them on a
		   standalone success page. HTMX consumes HX-Redirect to
		   navigate the whole page. */
		if r.URL.Query().Get("from") == "dashboard" {
			message := "Thanks — your talk proposal is in."
			if claimedInvitation {
				message = "Invitation accepted — your talk details are saved."
			}
			flash := url.QueryEscape(message)
			w.Header().Set("HX-Redirect", "/dashboard?flash="+flash)
			w.WriteHeader(http.StatusOK)
			return
		}

		if claimedInvitation {
			w.Write([]byte(helpers.SuccessApp("Invitation accepted! Your talk details are saved and your speaker ticket is on the way.")))
		} else {
			w.Write([]byte(helpers.SuccessApp("Your speaker application has been submitted! We'll be in touch.")))
		}
		return
	}

}

func RenderVolunteers(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	confs := listVolunteerConfs(w, ctx)
	err := ctx.TemplateCache.ExecuteTemplate(w, "embeds/volunteer_select.tmpl", &VolunteerPage{
		Confs: confs,
		Year:  helpers.CurrentYear(),
	})

	if err != nil {
		http.Error(w, "Unable to load page, please try again later", http.StatusInternalServerError)
		ctx.Err.Printf("/volunteers ExecuteTemplate failed ! %s", err.Error())
		return
	}
}

func RenderVolunteerConf(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	conf, err := helpers.FindConf(r, ctx)
	if err != nil {
		handle404(w, r, ctx)
		return
	}

	if !conf.Active {
		handle404(w, r, ctx)
		return
	}
	if !conf.VolunteerOpen() {
		handle404(w, r, ctx)
		return
	}

	jobs := listJobs(w, ctx)
	confs := listVolunteerConfs(w, ctx)

	switch r.Method {
	case http.MethodGet:
		// Pre-fill from the user's Speakers row when the
		// form is opened from a /dashboard "Sign up to
		// volunteer" link (hr+em query params verified).
		// Silent fallback when params are absent / wrong /
		// the user has no Speakers row — public visitors
		// get the blank form.
		//
		// Hometown rides along from the SpeakerConf for
		// THIS conf when one exists (the speaker has
		// already volunteered Hometown there); falls back
		// to blank otherwise.
		var prefill *types.Speaker
		var prefillHome string
		if email, _, vErr := validateVolEmail(r, ctx); vErr == nil {
			sps, scs, sErr := getters.GetSpeakerConfsByEmail(ctx, email)
			if sErr == nil && len(sps) > 0 {
				prefill = sps[0]
			}
			if sErr == nil {
				for _, sc := range scs {
					if sc == nil || sc.ComingFrom == "" {
						continue
					}
					for _, p := range sc.Proposals {
						if p != nil && p.ScheduleFor != nil && p.ScheduleFor.Ref == conf.Ref {
							prefillHome = sc.ComingFrom
							break
						}
					}
					if prefillHome != "" {
						break
					}
				}
			}
		}
		err = ctx.TemplateCache.ExecuteTemplate(w, "embeds/volunteer.tmpl", &VolunteerPage{
			Conf:            conf,
			Confs:           confs,
			YesJobs:         helpers.BuildJobs("yjob-", jobs, true),
			NoJobs:          helpers.BuildJobs("njob-", jobs, false),
			ConfItems:       helpers.GetOtherConfs(confs, *conf),
			DaysList:        conf.DaysList("days-", true),
			Prefill:         prefill,
			PrefillHometown: prefillHome,
			Year:            helpers.CurrentYear(),
		})

		if err != nil {
			http.Error(w, "Unable to load page, please try again later", http.StatusInternalServerError)
			ctx.Err.Printf("/volunteer/%s ExecuteTemplate failed ! %s", conf.Tag, err.Error())
			return
		}
		return
	case http.MethodPost:
		limitRequestBody(w, r, maxFormBodyBytes)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
		dec := newFormDecoder()
		var vol types.Volunteer
		err = dec.Decode(&vol, r.PostForm)
		if err != nil {
			ctx.Err.Printf("/volunteer/{conf} unable to decode form %s", err)
			w.Write([]byte(helpers.ErrVolApp("Unable to register you.")))
			return
		}
		trimVolunteer(&vol)
		vol.Shirt = validShirtCode(vol.Shirt)
		if vol.Shirt == "" {
			w.Write([]byte(helpers.ErrVolApp("Please select a valid shirt size.")))
			return
		}

		/* ten divided by two is five */
		if vol.Captcha != 5 {
			w.Write([]byte(helpers.ErrVolApp("Incorrect captcha. The answer is 5.")))
			return
		}

		vol.ParseAvailability("days-", r.PostForm)
		vol.OtherEvents = helpers.ParseFormConfs("conf-", r.PostForm, confs)
		vol.WorkYes = helpers.ParseFormJobs("yjob-", r.PostForm, jobs)
		vol.WorkNo = helpers.ParseFormJobs("njob-", r.PostForm, jobs)

		// The event comes from the routed, published volunteer page. Do not trust
		// a client-supplied ScheduleFor value to select a different conference.
		vol.ScheduleFor = []*types.Conf{conf}

		token, err := getters.CreateVolunteerApplicationRequest(ctx, &vol)
		if err != nil {
			ctx.Err.Printf("/volunteer/{conf} unable to stage volunteer %s", err)
			w.Write([]byte(helpers.ErrVolApp("Unable to register you.")))
			return
		}
		if err := sendVolunteerApplicationConfirmationEmail(ctx, &vol, conf, token); err != nil {
			ctx.Err.Printf("/volunteer/{conf} unable to send confirmation email: %s", err)
			w.Write([]byte(helpers.ErrVolApp("Unable to send your confirmation email. Please try again.")))
			return
		}

		w.Write([]byte(helpers.SuccessApp("Check your email to confirm your volunteer application. Nothing will be submitted until you confirm.")))
		return
	}

}

func RenderConf(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	conf, err := helpers.FindConf(r, ctx)
	if err != nil {
		handle404(w, r, ctx)
		return
	}
	if !conf.IsPublished() {
		handle404(w, r, ctx)
		return
	}

	// Stash a ?code= query in the session so the checkout page
	// can apply it without the visitor copy-pasting. The slot
	// depends on whether the code is buyer-facing (any non-zero
	// percent / fixed-amount discount) or a silent affiliate
	// referral (a `%0` code, which doesn't reduce the buyer's
	// price but still credits the affiliate at checkout):
	//
	//   - Buyer-facing → disc:{tag}     — pre-fills the visible
	//     Discount input + drives the price preview.
	//   - Silent affiliate → aff:{tag}  — invisible in the UI;
	//     a hidden form field carries it through checkout so
	//     the affiliate gets credited.
	//
	// Multi-conf stashing applies to both slots: a code valid for
	// vienna+nairobi auto-applies on either's checkout.
	//
	// Lookup is best-effort. An unknown / expired code falls back
	// to disc:{tag} for the landing conf (the checkout error path
	// surfaces the rejection there).
	if code := strings.TrimSpace(r.URL.Query().Get("code")); code != "" {
		disc, _ := getters.FindDiscount(ctx, code)
		stashKey := discountSessionKey
		if disc != nil && disc.DiscType == '%' && disc.Amount == 0 {
			stashKey = affiliateSessionKey
		}
		ctx.Session.Put(r.Context(), stashKey(conf.Tag), code)
		if disc != nil {
			allConfs, _ := getters.ListConfs(ctx)
			if len(disc.ConfRef) > 0 {
				// Code is pinned to specific confs — stash
				// for each one in the list.
				tagByRef := make(map[string]string, len(allConfs))
				for _, c := range allConfs {
					if c != nil {
						tagByRef[c.Ref] = c.Tag
					}
				}
				for _, ref := range disc.ConfRef {
					tag := tagByRef[ref]
					if tag == "" || tag == conf.Tag {
						continue
					}
					ctx.Session.Put(r.Context(), stashKey(tag), code)
				}
			} else {
				// Universal code (no ConfRef) — stash for
				// every active event so a visitor browsing
				// multiple confs in one session still gets
				// auto-apply on each one's checkout.
				for _, c := range allConfs {
					if c == nil || !c.Active || c.Tag == conf.Tag {
						continue
					}
					ctx.Session.Put(r.Context(), stashKey(c.Tag), code)
				}
			}
		}
	}

	if conf.Tag == "antarctica" || conf.Tag == "antarctica27" {
		if r.URL.Query().Get("checkout") == "1" {
			AntarcticaCheckout(w, r, ctx)
			return
		}
		renderAntarcticaConference(w, ctx, conf)
		return
	}

	talks, err := getters.GetTalksFor(ctx, conf.Tag)
	if err != nil {
		http.Error(w, "Unable to load page, please try again later", http.StatusInternalServerError)
		ctx.Err.Printf("Unable to fetch talks: %s", err.Error())
		return
	}

	var evSpeakers types.Speakers
	evSpeakers = acceptedSpeakersForConf(ctx, conf, talks)
	sort.Sort(evSpeakers)
	featuredSpeakers, communitySpeakers := splitFeaturedSpeakersForConf(ctx, conf, evSpeakers)

	soldCount, err := getters.SoldTix(ctx, conf)
	if err != nil {
		ctx.Err.Printf("Unable to fetch sold ticket count for '%s': %s", conf.Tag, err.Error())
	} else {
		conf.TixSold = soldCount
	}

	buckets, err := bucketTalks(ctx, conf, talks)
	if err != nil {
		http.Error(w, "Unable to load page, please try again later", http.StatusInternalServerError)
		ctx.Err.Printf("Unable to bucket '%s' talks: %s", conf.Tag, err.Error())
		return
	}

	days, err := talkDaysFromBuckets(buckets)
	if err != nil {
		http.Error(w, "Unable to load page, please try again later", http.StatusInternalServerError)
		ctx.Err.Printf("Unable to make days '%s' from talks: %s", conf.Tag, err.Error())
		return
	}

	// Per-day schedule strip data (doors / lunch / coffee). Best-effort
	// — a fetch failure leaves AgendaDays without time strips, which the
	// template handles by collapsing to chrono-only.
	var infosByDay map[int]*types.ConfInfo
	var confInfos []*types.ConfInfo
	if cis, err := getters.ListConfInfos(ctx, conf.Tag); err != nil {
		ctx.Err.Printf("/%s ListConfInfos failed (continuing): %s", conf.Tag, err)
	} else {
		confInfos = cis
		infosByDay = confInfosByDay(cis)
	}
	agendaDays := buildAgendaDays(ctx, conf, talks, infosByDay)

	// Flatten AgendaDays into a single chrono-ordered slice for the
	// JSON-LD subEvent[] emission. Each day's .All is already
	// status-filtered + sorted by buildAgendaDays.
	var scheduledSessions []*types.Session
	for _, d := range agendaDays {
		if d == nil {
			continue
		}
		scheduledSessions = append(scheduledSessions, d.All...)
	}

	// Populate countdown bounds + HasAgenda for the conf_nav widget
	// + agenda section without mutating the loaded Conf.
	confCopy := *conf
	confCopy.CountdownStart, confCopy.CountdownEnd = computeCountdownBounds(&confCopy, infosByDay)
	confCopy.HasAgenda = anyScheduledTalk(&confCopy, talks)

	confHotels := helpers.HotelsForConf(ctx, conf)
	satelliteEvents, err := getters.ListSatelliteEvents(ctx, conf.Ref, false)
	if err != nil {
		ctx.Err.Printf("/%s satellite events load failed (continuing): %s", conf.Tag, err)
	}
	conferenceMilestones, err := getters.ListConferenceMilestones(ctx, conf.Ref, false)
	if err != nil {
		ctx.Err.Printf("/%s important dates load failed (continuing): %s", conf.Tag, err)
	}

	viewer := auth.RequireOptional(r, ctx)
	hackathonCanAdmin := false
	hackathon, err := getters.GetCompetitionByConferenceID(ctx, conf.Ref)
	if err != nil {
		ctx.Err.Printf("/%s hackathon load failed (continuing): %s", conf.Tag, err)
	}
	var hackathonScheduleEvents []HackathonScheduleEvent
	var hackathonJudges []*types.CompetitionJudge
	var hackathonJudgesArePast bool
	var hackathonJudgesLabel string
	var hackathonPlaceRows []*HackathonPlaceRow
	var hackathonPrizePoolSats int64
	var hackathonOrgs map[string]*types.Org
	if hackathon != nil {
		hackathonViewer := hackathonViewerFromIdentity(viewer, conf)
		hackathonCanAdmin = hackathonViewer.Admin || hackathonViewer.Manager
		if hackathon.Visibility != getters.CompetitionVisibilityPublic && !hackathonCanAdmin {
			hackathon = nil
			hackathonCanAdmin = false
		}
	}
	if hackathon != nil {
		hackathonScheduleEvents, err = loadLocalizedHackathonScheduleEvents(ctx, hackathon, conf)
		if err != nil {
			ctx.Err.Printf("/%s hackathon schedule events %s failed (continuing): %s", conf.Tag, hackathon.ID, err)
		}
		hackathonJudges, err = getters.ListCompetitionJudges(ctx, hackathon.ID)
		if err != nil {
			ctx.Err.Printf("/%s hackathon judges %s failed (continuing): %s", conf.Tag, hackathon.ID, err)
		}
		if len(hackathonJudges) == 0 {
			priorCompetition, priorConf, priorErr := previousPublicHackathon(ctx, hackathon, conf)
			if priorErr != nil {
				ctx.Err.Printf("/%s previous hackathon judges lookup failed (continuing): %s", conf.Tag, priorErr)
			} else if priorCompetition != nil && priorConf != nil {
				priorJudges, judgesErr := getters.ListCompetitionJudges(ctx, priorCompetition.ID)
				if judgesErr != nil {
					ctx.Err.Printf("/%s previous hackathon judges %s failed (continuing): %s", conf.Tag, priorCompetition.ID, judgesErr)
				} else if len(priorJudges) > 0 {
					hackathonJudges = limitHackathonJudges(priorJudges, 6)
					hackathonJudgesArePast = true
					hackathonJudgesLabel = publicHackathonConferenceName(priorConf.Desc)
				}
			}
		}
		hackathonOrgs, err = loadHackathonOrgMap(ctx)
		if err != nil {
			ctx.Err.Printf("/%s hackathon orgs %s failed (continuing): %s", conf.Tag, hackathon.ID, err)
		}
		hackathonPlaceRows, hackathonPrizePoolSats, err = loadConfHackathonPlaceRows(ctx, hackathon.ID, hackathon.ResultsFinalizedAt != nil, hackathonOrgs)
		if err != nil {
			ctx.Err.Printf("/%s hackathon place rows %s failed (continuing): %s", conf.Tag, hackathon.ID, err)
		}
		if hackathon.ResultsFinalizedAt != nil && len(hackathonPlaceRows) > 0 {
			hackathonProjectMembers, membersErr := getters.ListProjectMembersForCompetition(ctx, hackathon.ID)
			if membersErr != nil {
				ctx.Err.Printf("/%s hackathon project members %s failed (continuing): %s", conf.Tag, hackathon.ID, membersErr)
			} else {
				attachHackathonPlaceRowMembers(hackathonPlaceRows, hackathonProjectMembers)
			}
		}
	}
	confCopy.ShowHackathon = hackathon != nil && hackathon.Visibility == getters.CompetitionVisibilityPublic
	conf = &confCopy

	inventory, inventoryErr := getters.TicketInventory(ctx, conf.Ref)
	var evergreen []EvergreenTicketOption
	if inventoryErr != nil {
		ctx.Err.Printf("ticket availability: %s", inventoryErr)
	} else {
		soldCount = inventory.Sold + inventory.Held
		for _, t := range conf.Tickets {
			if t.Evergreen && !t.Disabled {
				evergreen = append(evergreen, EvergreenTicketOption{Ticket: t, Remaining: inventory.Remaining(t, conf.Tickets, time.Now())})
			}
		}
	}
	offers, offerErr := getters.ListCheckoutOffers(ctx, conf.Ref, true)
	if offerErr != nil {
		ctx.Err.Printf("checkout offers: %s", offerErr)
	}
	currTix := findCurrTix(conf, soldCount)
	if inventoryErr != nil {
		currTix = nil
	}
	maxTix := findMaxTix(conf)
	importantDates := buildConferenceImportantDates(conf, conferenceMilestones, time.Now())

	var tixLeft uint
	if currTix == nil {
		tixLeft = 0
	} else {
		tixLeft = currTix.Max - soldCount
	}
	tmplTag := "conf/generic.tmpl"
	confPage := &ConfPage{
		Evergreen:               evergreen,
		CheckoutOffers:          offers,
		CommunityPool:           publicCommunityPool(r.Context(), ctx, conf),
		Conf:                    conf,
		Hotels:                  confHotels,
		Tix:                     currTix,
		MaxTix:                  maxTix,
		Sold:                    soldCount,
		TixLeft:                 tixLeft,
		Talks:                   talks,
		EventSpeakers:           evSpeakers,
		FeaturedSpeakers:        featuredSpeakers,
		CommunitySpeakers:       communitySpeakers,
		AttendeeSponsors:        conferenceAttendeeSponsors(ctx, conf, evSpeakers),
		SteeringCommittee:       conferenceCommittee(ctx, conf),
		Tracks:                  publicEventTracks(ctx, conf),
		Buckets:                 buckets,
		Days:                    days,
		AgendaDays:              agendaDays,
		ConfInfos:               confInfos,
		ScheduledSessions:       scheduledSessions,
		SatelliteEvents:         satelliteEvents,
		ImportantDates:          importantDates,
		Hackathon:               hackathon,
		HackathonScheduleEvents: hackathonScheduleEvents,
		HackathonJudges:         hackathonJudges,
		HackathonJudgesArePast:  hackathonJudgesArePast,
		HackathonJudgesLabel:    hackathonJudgesLabel,
		HackathonPlaceRows:      hackathonPlaceRows,
		HackathonPrizePoolSats:  hackathonPrizePoolSats,
		HackathonCanAdmin:       hackathonCanAdmin,
		Year:                    helpers.CurrentYear(),
	}
	err = renderLocalizedConference(w, r, ctx, tmplTag, confPage)
	if err != nil {
		http.Error(w, "Unable to load page, please try again later", http.StatusInternalServerError)
		ctx.Err.Printf("/%s ExecuteTemplate failed ! %s", conf.Tag, err.Error())
		return
	}
}

func RenderConfAgenda(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	conf, err := helpers.FindConf(r, ctx)
	if err != nil {
		handle404(w, r, ctx)
		return
	}
	if !conf.IsPublished() {
		handle404(w, r, ctx)
		return
	}

	talks, err := getters.GetTalksFor(ctx, conf.Tag)
	if err != nil {
		http.Error(w, "Unable to load agenda, please try again later", http.StatusInternalServerError)
		ctx.Err.Printf("/%s/agenda unable to fetch talks: %s", conf.Tag, err.Error())
		return
	}

	var infosByDay map[int]*types.ConfInfo
	var confInfos []*types.ConfInfo
	if cis, err := getters.ListConfInfos(ctx, conf.Tag); err != nil {
		ctx.Err.Printf("/%s/agenda ListConfInfos failed (continuing): %s", conf.Tag, err)
	} else {
		confInfos = cis
		infosByDay = confInfosByDay(cis)
	}
	agendaDays := buildAgendaDays(ctx, conf, talks, infosByDay)

	confCopy := *conf
	confCopy.CountdownStart, confCopy.CountdownEnd = computeCountdownBounds(&confCopy, infosByDay)
	conf = publicHackathonNavConference(ctx, &confCopy, talks)

	if err := ctx.TemplateCache.ExecuteTemplate(w, "conf/agenda.tmpl", &ConfPage{
		Conf:       conf,
		Talks:      talks,
		AgendaDays: agendaDays,
		ConfInfos:  confInfos,
		Year:       helpers.CurrentYear(),
	}); err != nil {
		http.Error(w, "Unable to load agenda, please try again later", http.StatusInternalServerError)
		ctx.Err.Printf("/%s/agenda ExecuteTemplate failed: %s", conf.Tag, err.Error())
		return
	}
}

func RenderConfSpeakers(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	conf, err := helpers.FindConf(r, ctx)
	if err != nil {
		handle404(w, r, ctx)
		return
	}
	if !conf.IsPublished() {
		handle404(w, r, ctx)
		return
	}

	talks, err := getters.GetTalksFor(ctx, conf.Tag)
	if err != nil {
		http.Error(w, "Unable to load speakers, please try again later", http.StatusInternalServerError)
		ctx.Err.Printf("/%s/speakers unable to fetch talks: %s", conf.Tag, err.Error())
		return
	}

	evSpeakers := acceptedSpeakersForConf(ctx, conf, talks)
	sort.Sort(evSpeakers)

	var infosByDay map[int]*types.ConfInfo
	if cis, err := getters.ListConfInfos(ctx, conf.Tag); err != nil {
		ctx.Err.Printf("/%s/speakers ListConfInfos failed (continuing): %s", conf.Tag, err)
	} else {
		infosByDay = confInfosByDay(cis)
	}

	confCopy := *conf
	confCopy.CountdownStart, confCopy.CountdownEnd = computeCountdownBounds(&confCopy, infosByDay)
	conf = publicHackathonNavConference(ctx, &confCopy, talks)

	if err := ctx.TemplateCache.ExecuteTemplate(w, "conf/speakers.tmpl", &ConfPage{
		Conf:             conf,
		Talks:            talks,
		EventSpeakers:    evSpeakers,
		AttendeeSponsors: conferenceAttendeeSponsors(ctx, conf, evSpeakers),
		Year:             helpers.CurrentYear(),
	}); err != nil {
		http.Error(w, "Unable to load speakers, please try again later", http.StatusInternalServerError)
		ctx.Err.Printf("/%s/speakers ExecuteTemplate failed: %s", conf.Tag, err.Error())
		return
	}
}

func getSponsorOpps() []types.CheckItem {
	return []types.CheckItem{
		{ItemID: "opp-event", ItemDesc: "Event Sponsorship"},
		{ItemID: "opp-track", ItemDesc: "Track sponsorship"},
		{ItemID: "opp-hackathon", ItemDesc: "Hackathon Sponsorship"},
		{ItemID: "opp-workshop", ItemDesc: "Workshop Sponsorship"},
		{ItemID: "opp-happy-hour", ItemDesc: "Happy Hour / After Party"},
		{ItemID: "opp-lanyard", ItemDesc: "Lanyards / Swag"},
		{ItemID: "opp-other", ItemDesc: "Other"},
	}
}

func SponsorPage(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	confs := listConfs(w, ctx)
	if confs == nil {
		return
	}

	switch r.Method {
	case http.MethodGet:
		track, err := sponsorInquiryTrack(ctx, r.URL.Query().Get("event"), r.URL.Query().Get("track"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		// Build conf items from all active future confs
		var confItems []types.CheckItem
		for _, c := range confs {
			if !c.Active || !c.InFuture() || !c.IsPublished() {
				continue
			}
			confItems = append(confItems, types.CheckItem{
				ItemID:   "conf-" + c.Ref,
				Checked:  track != nil && track.ConferenceID == c.Ref,
				ItemDesc: c.Desc + " " + c.DateDesc,
			})
		}

		opps := getSponsorOpps()
		if track != nil {
			for i := range opps {
				opps[i].Checked = opps[i].ItemID == "opp-track"
			}
		}
		err = ctx.TemplateCache.ExecuteTemplate(w, "embeds/sponsor.tmpl", &SponsorFormPage{
			Track:       track,
			Confs:       confs,
			ConfItems:   confItems,
			SponsorOpps: opps,
			Year:        helpers.CurrentYear(),
		})
		if err != nil {
			http.Error(w, "Unable to load page", http.StatusInternalServerError)
			ctx.Err.Printf("/sponsor ExecuteTemplate failed: %s", err.Error())
		}
		return
	case http.MethodPost:
		limitRequestBody(w, r, maxFormBodyBytes)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}

		name := strings.TrimSpace(r.FormValue("Name"))
		phone := strings.TrimSpace(r.FormValue("Phone"))
		email := strings.TrimSpace(r.FormValue("Email"))
		signal := strings.TrimSpace(r.FormValue("Signal"))
		telegram := strings.TrimSpace(r.FormValue("Telegram"))
		contactAt := strings.TrimSpace(r.FormValue("ContactAt"))
		org := strings.TrimSpace(r.FormValue("Org"))
		orgSite := strings.TrimSpace(r.FormValue("OrgSite"))
		orgTwitter := types.ParseTwitter(r.FormValue("OrgTwitter")).Handle
		orgNostr := strings.TrimSpace(r.FormValue("OrgNostr"))
		budget := strings.TrimSpace(r.FormValue("Budget"))
		discoveredVia := strings.TrimSpace(r.FormValue("DiscoveredVia"))
		comments := strings.TrimSpace(r.FormValue("Comments"))
		captcha := strings.TrimSpace(r.FormValue("Captcha"))

		if captcha != "5" {
			w.Write([]byte(helpers.ErrApp("Incorrect captcha. The answer is 5.", "sponsors")))
			return
		}

		if email == "" || !strings.Contains(email, "@") {
			w.Write([]byte(helpers.ErrApp("Please provide a valid email address.", "sponsors")))
			return
		}

		if name == "" || org == "" {
			w.Write([]byte(helpers.ErrApp("Name and organization are required.", "sponsors")))
			return
		}

		track, err := sponsorInquiryTrack(ctx, r.FormValue("TrackEvent"), r.FormValue("TrackSlug"))
		if err != nil {
			w.Write([]byte(helpers.ErrApp(err.Error(), "sponsors")))
			return
		}
		trackContext := ""
		if track != nil {
			scope := "This event"
			if r.FormValue("TrackScope") == "series" {
				scope = "Annual series (events to confirm)"
			}
			trackContext = fmt.Sprintf("Track sponsorship: %s — %s. Scope: %s. %s", track.Name, track.ConferenceName, scope, ctx.Env.GetURI()+track.URL())
			comments = trackContext + "\n\n" + comments
		}
		// Collect selected conferences
		var selectedConfs []string
		for key := range r.PostForm {
			if strings.HasPrefix(key, "conf-") {
				confRef := strings.TrimPrefix(key, "conf-")
				for _, c := range confs {
					if c.Ref == confRef {
						selectedConfs = append(selectedConfs, c.Desc+" "+c.DateDesc)
						break
					}
				}
			}
		}

		// Collect selected sponsor opps
		var selectedOpps []string
		for _, opp := range getSponsorOpps() {
			if r.FormValue(opp.ItemID) != "" {
				selectedOpps = append(selectedOpps, opp.ItemDesc)
			}
		}

		if trackContext != "" {
			selectedOpps = append(selectedOpps, trackContext)
		}
		htmlBody := fmt.Sprintf(
			"<h3>Sponsor Inquiry</h3>"+
				"<p><strong>Name:</strong> %s</p>"+
				"<p><strong>Email:</strong> %s</p>"+
				"<p><strong>Phone:</strong> %s</p>"+
				"<p><strong>Signal:</strong> %s</p>"+
				"<p><strong>Telegram:</strong> %s</p>"+
				"<p><strong>Best way to contact:</strong> %s</p>"+
				"<hr/>"+
				"<p><strong>Organization:</strong> %s</p>"+
				"<p><strong>Website:</strong> %s</p>"+
				"<p><strong>X:</strong> %s</p>"+
				"<p><strong>Nostr:</strong> %s</p>"+
				"<hr/>"+
				"<p><strong>Budget:</strong> %s</p>"+
				"<p><strong>Events:</strong> %s</p>"+
				"<p><strong>Interested in:</strong> %s</p>"+
				"<p><strong>Discovered via:</strong> %s</p>"+
				"<hr/>"+
				"<p><strong>Comments:</strong></p><p>%s</p>",
			template.HTMLEscapeString(name), template.HTMLEscapeString(email), template.HTMLEscapeString(phone), template.HTMLEscapeString(signal), template.HTMLEscapeString(telegram), template.HTMLEscapeString(contactAt),
			template.HTMLEscapeString(org), template.HTMLEscapeString(orgSite), template.HTMLEscapeString(orgTwitter), template.HTMLEscapeString(orgNostr),
			template.HTMLEscapeString(budget), template.HTMLEscapeString(strings.Join(selectedConfs, ", ")), template.HTMLEscapeString(strings.Join(selectedOpps, ", ")),
			template.HTMLEscapeString(discoveredVia), template.HTMLEscapeString(comments))

		textBody := fmt.Sprintf(
			"Sponsor Inquiry\n\nName: %s\nEmail: %s\nPhone: %s\nSignal: %s\nTelegram: %s\nBest way to contact: %s\n\n"+
				"Organization: %s\nWebsite: %s\nX: %s\nNostr: %s\n\n"+
				"Budget: %s\nEvents: %s\nInterested in: %s\nDiscovered via: %s\n\nComments:\n%s",
			name, email, phone, signal, telegram, contactAt,
			org, orgSite, orgTwitter, orgNostr,
			budget, strings.Join(selectedConfs, ", "), strings.Join(selectedOpps, ", "),
			discoveredVia, comments)

		mail := &emails.Mail{
			JobKey:   fmt.Sprintf("sponsor-%s-%d", email, time.Now().Unix()),
			Email:    "sponsor@btcpp.dev",
			ReplyTo:  email,
			Title:    fmt.Sprintf("Sponsor Inquiry: %s (%s)", org, name),
			SendAt:   time.Now(),
			HTMLBody: []byte(htmlBody),
			TextBody: []byte(textBody),
		}

		if track != nil {
			mail.Title = fmt.Sprintf("Track sponsorship: %s / %s — %s", track.Name, track.ConferenceTag, org)
		}
		err = emails.ComposeAndSendMail(ctx, mail)
		if err != nil {
			ctx.Err.Printf("/sponsor failed to send email: %s", err.Error())
			w.Write([]byte(helpers.ErrApp("Unable to send your inquiry. Please try again.", "sponsors")))
			return
		}

		// Send a copy to the submitter
		copyMail := &emails.Mail{
			JobKey:   fmt.Sprintf("sponsor-copy-%s-%d", email, time.Now().Unix()),
			Email:    email,
			ReplyTo:  "sponsor@btcpp.dev",
			Title:    fmt.Sprintf("Your Sponsor Inquiry: %s", org),
			SendAt:   time.Now(),
			HTMLBody: []byte("<p>Thanks for your interest in sponsoring bitcoin++! Here's a copy of your inquiry:</p><hr/>" + htmlBody),
			TextBody: []byte("Thanks for your interest in sponsoring bitcoin++! Here's a copy of your inquiry:\n\n" + textBody),
		}

		err = emails.ComposeAndSendMail(ctx, copyMail)
		if err != nil {
			ctx.Err.Printf("/sponsor failed to send copy to %s: %s", email, err.Error())
			// Don't fail the whole submission for a copy failure
		}

		if r.PostFormValue("Subscribe") == "on" {
			_, token := helpers.GetSubscribeToken(ctx.Env.HMACKey[:], email, "newsletter", uint64(time.Now().UnixNano()))
			if _, err := emails.SendNewsletterSubEmail(ctx, email, token, "newsletter"); err != nil {
				ctx.Err.Printf("Sponsor newsletter confirmation failed: %s", err)
				w.Write([]byte(helpers.SuccessApp("Your sponsor inquiry has been sent, but the newsletter confirmation could not be sent. Please use the newsletter signup form to try again.")))
				return
			}
		}

		ctx.Infos.Printf("Sponsor inquiry from %s (%s) at %s", name, email, org)
		message := "Your sponsor inquiry has been sent! We'll get back to you soon."
		if r.PostFormValue("Subscribe") == "on" {
			message += " Please check your email to confirm your newsletter subscription."
		}
		w.Write([]byte(helpers.SuccessApp(message)))
		return
	}
}

func ContactPage(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	switch r.Method {
	case http.MethodGet:
		err := ctx.TemplateCache.ExecuteTemplate(w, "embeds/contact.tmpl", &struct {
			Year          uint
			SocialCardURL string
		}{
			Year:          helpers.CurrentYear(),
			SocialCardURL: siteSocialCardPath("contact", "", contactSocialCard()),
		})
		if err != nil {
			http.Error(w, "Unable to load page", http.StatusInternalServerError)
			ctx.Err.Printf("/contact ExecuteTemplate failed: %s", err.Error())
		}
		return
	case http.MethodPost:
		limitRequestBody(w, r, maxFormBodyBytes)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}

		name := r.FormValue("Name")
		phone := r.FormValue("Phone")
		email := r.FormValue("Email")
		contactAt := r.FormValue("ContactAt")
		message := r.FormValue("Message")
		captcha := r.FormValue("Captcha")

		if captcha != "5" {
			w.Write([]byte(helpers.ErrApp("Incorrect captcha. The answer is 5.", "hello")))
			return
		}

		if email == "" || !strings.Contains(email, "@") {
			w.Write([]byte(helpers.ErrApp("Please provide a valid email address.", "hello")))
			return
		}

		if name == "" || message == "" {
			w.Write([]byte(helpers.ErrApp("Name and message are required.", "hello")))
			return
		}

		htmlBody := fmt.Sprintf(
			"<h3>Contact Form Submission</h3>"+
				"<p><strong>Name:</strong> %s</p>"+
				"<p><strong>Email:</strong> %s</p>"+
				"<p><strong>Phone:</strong> %s</p>"+
				"<p><strong>Best way to contact:</strong> %s</p>"+
				"<hr/>"+
				"<p>%s</p>",
			template.HTMLEscapeString(name), template.HTMLEscapeString(email), template.HTMLEscapeString(phone), template.HTMLEscapeString(contactAt), template.HTMLEscapeString(message))

		textBody := fmt.Sprintf(
			"Contact Form Submission\n\nName: %s\nEmail: %s\nPhone: %s\nBest way to contact: %s\n\n%s",
			name, email, phone, contactAt, message)

		mail := &emails.Mail{
			JobKey:   fmt.Sprintf("contact-%s-%d", email, time.Now().Unix()),
			Email:    "inbox@btcpp.dev",
			ReplyTo:  email,
			Title:    fmt.Sprintf("Contact Form: %s", name),
			SendAt:   time.Now(),
			HTMLBody: []byte(htmlBody),
			TextBody: []byte(textBody),
		}

		err := emails.ComposeAndSendMail(ctx, mail)
		if err != nil {
			ctx.Err.Printf("/contact failed to send email: %s", err.Error())
			w.Write([]byte(helpers.ErrApp("Unable to send your message. Please try again.", "hello")))
			return
		}

		ctx.Infos.Printf("Contact form submitted by %s (%s)", name, email)
		w.Write([]byte(helpers.SuccessApp("Your message has been sent! We'll get back to you soon.")))
		return
	}
}

func RenderPage(w http.ResponseWriter, r *http.Request, ctx *config.AppContext, page string) {

	confList := listConfs(w, ctx)
	if confList == nil {
		return
	}

	// Single Notion call (empty tag = all rows) so the homepage's
	// countdown widget on each conf card has the same per-day-strip
	// bounds the per-conf page uses. Bucket by tag → day for cheap
	// per-conf lookup.
	infosByTag := map[string]map[int]*types.ConfInfo{}
	if cis, err := getters.ListConfInfos(ctx, ""); err != nil {
		ctx.Err.Printf("/%s ListConfInfos for index countdown (continuing): %s", page, err)
	} else {
		for _, ci := range cis {
			if ci == nil || ci.Day < 1 || ci.ConfTag == "" {
				continue
			}
			m, ok := infosByTag[ci.ConfTag]
			if !ok {
				m = map[int]*types.ConfInfo{}
				infosByTag[ci.ConfTag] = m
			}
			m[ci.Day] = ci
		}
	}

	hackathonConfs := publicHackathonConfs(ctx, page)

	// Shallow-copy each conf before populating the runtime-only
	// CountdownStart/End and hackathon link fields.
	enriched := make([]*types.Conf, 0, len(confList))
	for _, c := range confList {
		if c == nil {
			continue
		}
		copy := *c
		copy.CountdownStart, copy.CountdownEnd = computeCountdownBounds(&copy, infosByTag[copy.Tag])
		if hackathonConfs[copy.Ref] {
			copy.ShowHackathon = true
			copy.HackathonURL = "/" + url.PathEscape(copy.Tag) + "#hackathon"
		}
		enriched = append(enriched, &copy)
	}

	featuredSpeakers := homeFeaturedSpeakers(ctx)
	var archiveRain []*HomeArchiveRainItem
	if page == "index" {
		archiveRain = homeArchiveRain(ctx, featuredSpeakers)
	}
	data := HomePageData{
		Confs:            enriched,
		Upcoming:         homeUpcomingConfs(enriched),
		Past:             homePastConfs(enriched),
		Years:            homeTimelineYears(enriched),
		Sponsors:         homeSponsors(ctx, enriched, time.Now()),
		FeaturedSpeakers: featuredSpeakers,
		ArchiveRain:      archiveRain,
		MapMarkers:       homeMapMarkers(enriched),
		Year:             helpers.CurrentYear(),
	}
	if page == "timeline" {
		data.SocialCardURL = siteSocialCardPath("events", "", eventsSocialCard(ctx, enriched))
	} else {
		data.SeasonPassDestinations = homeSeasonPassDestinations(ctx)
		data.SocialCardURL = siteSocialCardPath("home", "", homeSocialCard(ctx, enriched))
	}

	template := fmt.Sprintf("embeds/%s.tmpl", page)
	err := ctx.TemplateCache.ExecuteTemplate(w, template, &data)

	if err != nil {
		http.Error(w, "Unable to load page, please try again later", http.StatusInternalServerError)
		ctx.Err.Printf("/%s ExecuteTemplate failed ! %s", page, err.Error())
	}
}

func homeArchiveRain(ctx *config.AppContext, featuredSpeakers []*types.Speaker) []*HomeArchiveRainItem {
	const perKind = 12
	assets, err := getters.ListHomepageArchiveAssets(ctx, perKind)
	if err != nil {
		ctx.Err.Printf("/ homepage archive rain (continuing): %s", err)
		return nil
	}
	if !ctx.InProduction {
		assets = homeArchiveRainDevAssets(assets, featuredSpeakers, perKind)
	}
	return decorativeArchiveRain(assets, 24)
}

func decorativeArchiveRain(assets []*getters.HomepageArchiveAsset, count int) []*HomeArchiveRainItem {
	assets = repeatHomepageArchiveAssets(assets, count)
	sizes := []int{88, 112, 144, 176, 208, 128, 192, 96, 224, 156, 120, 184}
	durations := []int{20, 23, 26, 28, 22, 25, 29, 24, 27, 21, 26, 30}
	laneFractions := []float64{.02, .18, .35, .52, .70, .88, .10, .27, .44, .61, .78, .94}
	items := make([]*HomeArchiveRainItem, 0, len(assets))
	for i, asset := range assets {
		if asset == nil {
			continue
		}
		size := sizes[i%len(sizes)]
		duration := durations[i%len(durations)]
		// Distribute each card through the animation's full progress at first
		// paint so the page opens in the middle of an established rainstorm.
		delay := -((i*duration)/len(assets) + 1)
		fraction := laneFractions[i%len(laneFractions)]
		x := fmt.Sprintf("calc((100vw - var(--rain-card-size)) * %.2f)", fraction)
		items = append(items, &HomeArchiveRainItem{
			Kind: asset.Kind, Image: asset.Image, Label: asset.Label,
			Style: fmt.Sprintf("--rain-x:%s;--rain-size:%dpx;--rain-duration:%ds;--rain-delay:%ds;--rain-tilt:%ddeg", x, size, duration, delay, (i%7)-3),
		})
	}
	return items
}

func whoIsPeopleRain(people []*WhoIsPerson) []*HomeArchiveRainItem {
	assets := make([]*getters.HomepageArchiveAsset, 0, len(people))
	for _, person := range people {
		if person == nil || person.Speaker == nil || strings.TrimSpace(person.Speaker.Photo) == "" {
			continue
		}
		assets = append(assets, &getters.HomepageArchiveAsset{
			Kind: "speaker", Image: person.Speaker.Photo, Label: person.Speaker.Name,
		})
	}
	return decorativeArchiveRain(assets, 24)
}

func homeArchiveRainDevAssets(assets []*getters.HomepageArchiveAsset, featuredSpeakers []*types.Speaker, perKind int) []*getters.HomepageArchiveAsset {
	talks := make([]*getters.HomepageArchiveAsset, 0, perKind)
	speakers := make([]*getters.HomepageArchiveAsset, 0, perKind)
	for _, asset := range assets {
		if asset == nil {
			continue
		}
		if asset.Kind == "talk" {
			talks = append(talks, asset)
		} else if asset.Kind == "speaker" {
			speakers = append(speakers, asset)
		}
	}
	for _, speaker := range featuredSpeakers {
		if len(speakers) >= perKind {
			break
		}
		if speaker != nil && strings.TrimSpace(speaker.Photo) != "" {
			speakers = append(speakers, &getters.HomepageArchiveAsset{
				Kind: "speaker", Image: speaker.Photo, Label: speaker.Name,
			})
		}
	}
	talks = repeatHomepageArchiveAssets(talks, perKind)
	speakers = repeatHomepageArchiveAssets(speakers, perKind)
	result := make([]*getters.HomepageArchiveAsset, 0, len(talks)+len(speakers))
	for i := 0; i < perKind; i++ {
		if i < len(talks) {
			result = append(result, talks[i])
		}
		if i < len(speakers) {
			result = append(result, speakers[i])
		}
	}
	return result
}

func repeatHomepageArchiveAssets(assets []*getters.HomepageArchiveAsset, count int) []*getters.HomepageArchiveAsset {
	if len(assets) == 0 || count <= 0 {
		return nil
	}
	if len(assets) >= count {
		return append([]*getters.HomepageArchiveAsset(nil), assets[:count]...)
	}
	result := append([]*getters.HomepageArchiveAsset(nil), assets...)
	for len(result) < count {
		result = append(result, assets[len(result)%len(assets)])
	}
	return result
}

func homeFeaturedSpeakers(ctx *config.AppContext) []*types.Speaker {
	speakers, err := getters.ListHomepageFeaturedSpeakers(ctx)
	if err != nil {
		ctx.Err.Printf("/ homepage featured speakers (continuing): %s", err)
		return nil
	}
	return speakers
}

func homeUpcomingConfs(confs []*types.Conf) []*types.Conf {
	return homeUpcomingConfsAt(confs, time.Now())
}

func homeUpcomingConfsAt(confs []*types.Conf, now time.Time) []*types.Conf {
	out := make([]*types.Conf, 0, len(confs))
	for _, c := range confs {
		if c != nil && c.IsInActiveEventListAt(now) {
			out = append(out, c)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].StartDate.Before(out[j].StartDate)
	})
	return out
}

func homePastConfs(confs []*types.Conf) []*types.Conf {
	return homePastConfsAt(confs, time.Now())
}

func homePastConfsAt(confs []*types.Conf, now time.Time) []*types.Conf {
	out := make([]*types.Conf, 0, len(confs))
	for _, c := range confs {
		if c != nil && c.IsPublished() && !c.IsInActiveEventListAt(now) {
			out = append(out, c)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].StartDate.After(out[j].StartDate)
	})
	return out
}

func homeTimelineYears(confs []*types.Conf) []*HomeTimelineYear {
	byYear := map[int][]*types.Conf{}
	for _, c := range confs {
		if c == nil || !c.IsPublished() || c.StartDate.IsZero() {
			continue
		}
		year := c.StartDate.In(c.Loc()).Year()
		byYear[year] = append(byYear[year], c)
	}
	years := make([]int, 0, len(byYear))
	for y := range byYear {
		years = append(years, y)
	}
	sort.Sort(sort.Reverse(sort.IntSlice(years)))
	out := make([]*HomeTimelineYear, 0, len(years))
	for _, y := range years {
		items := byYear[y]
		sort.SliceStable(items, func(i, j int) bool {
			return items[i].StartDate.After(items[j].StartDate)
		})
		out = append(out, &HomeTimelineYear{Year: y, Confs: items})
	}
	return out
}

func homeMapMarkers(confs []*types.Conf) []*HomeMapMarker {
	type markerGroup struct {
		x      float64
		y      float64
		marker *HomeMapMarker
	}
	groups := map[string]*markerGroup{}
	for _, conf := range confs {
		if conf == nil || !conf.IsPublished() {
			continue
		}
		x, y, ok := homeMapPosition(conf)
		if !ok {
			continue
		}
		label := strings.TrimSpace(conf.MapLabel)
		if label == "" {
			label = conf.Desc
		}
		side := normalizeMapLabelSide(conf.MapLabelSide)
		// A returning city can have a new regional label; keep its editions
		// on one pin instead of stacking separate markers at the same point.
		key := fmt.Sprintf("%.2f|%.2f", x, y)
		group := groups[key]
		if group == nil {
			group = &markerGroup{
				x: x,
				y: y,
				marker: &HomeMapMarker{
					Conf:      conf,
					X:         x,
					Y:         y,
					Label:     label,
					Style:     fmt.Sprintf("left: %.2f%%; top: %.2f%%;", x, y),
					LabelSide: side,
				},
			}
			groups[key] = group
		}
		if conf.IsInActiveEventList() {
			if !group.marker.Upcoming {
				group.marker.Label = label
				group.marker.LabelSide = side
			}
			group.marker.Upcoming = true
		}
		group.marker.Editions = append(group.marker.Editions, &HomeMapEdition{
			Conf:        conf,
			Label:       conf.Desc,
			Date:        conf.DateDesc,
			EditionType: conf.EditionType,
			Upcoming:    conf.IsInActiveEventList(),
		})
		if group.marker.Conf == nil || conf.StartDate.Before(group.marker.Conf.StartDate) {
			group.marker.Conf = conf
		}
	}
	out := make([]*HomeMapMarker, 0, len(groups))
	for _, group := range groups {
		sort.SliceStable(group.marker.Editions, func(i, j int) bool {
			return group.marker.Editions[i].Conf.StartDate.After(group.marker.Editions[j].Conf.StartDate)
		})
		out = append(out, group.marker)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Upcoming != out[j].Upcoming {
			return !out[i].Upcoming
		}
		return out[i].Conf.StartDate.Before(out[j].Conf.StartDate)
	})
	return out
}

func homeMapPosition(conf *types.Conf) (float64, float64, bool) {
	if conf.MapXPercent > 0 && conf.MapYPercent > 0 {
		return clampPercent(conf.MapXPercent), clampPercent(conf.MapYPercent), true
	}
	if conf.MapLatitude == 0 && conf.MapLongitude == 0 {
		return 0, 0, false
	}
	x := (conf.MapLongitude + 180) / 360 * 100
	y := (90 - conf.MapLatitude) / 180 * 100
	return clampPercent(x), clampPercent(y), true
}

func clampPercent(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}

func homeSponsors(ctx *config.AppContext, confs []*types.Conf, now time.Time) []*HomeSponsor {
	if now.IsZero() {
		now = time.Now()
	}
	currentYear := now.Year()
	keepLevels := map[string]bool{
		"Headline": true,
		"Workshop": true,
	}
	seen := map[string]bool{}
	var out []*HomeSponsor
	for _, conf := range confs {
		if conf == nil || conf.Ref == "" || conf.StartDate.IsZero() {
			continue
		}
		year := conf.StartDate.In(conf.Loc()).Year()
		if year < currentYear-1 || year > currentYear {
			continue
		}
		for _, tier := range SponsorTiersForConf(ctx, conf.Ref) {
			if tier == nil || !keepLevels[tier.Level] {
				continue
			}
			for _, sp := range tier.Sponsors {
				if sp == nil || sp.Org == nil {
					continue
				}
				key := strings.ToLower(strings.TrimSpace(sp.Org.Ref + "|" + tier.Level))
				if key == "|"+strings.ToLower(tier.Level) {
					key = strings.ToLower(strings.TrimSpace(sp.Org.Name + "|" + tier.Level))
				}
				if seen[key] {
					continue
				}
				seen[key] = true
				out = append(out, &HomeSponsor{
					Name:      sp.Org.Name,
					Level:     tier.Level,
					LogoDark:  strings.TrimSpace(sp.Org.LogoDark),
					LogoLight: strings.TrimSpace(sp.Org.LogoLight),
					URL:       strings.TrimSpace(sp.Org.Website),
				})
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		ri := homeSponsorRank(out[i].Level)
		rj := homeSponsorRank(out[j].Level)
		if ri != rj {
			return ri < rj
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out
}

func homeSponsorRank(level string) int {
	switch normalizeLevel(level) {
	case "Headline":
		return 0
	case "Workshop":
		return 1
	default:
		return 2
	}
}

func publicHackathonConfs(ctx *config.AppContext, page string) map[string]bool {
	competitions, err := getters.ListCompetitions(ctx)
	if err != nil {
		ctx.Err.Printf("/%s ListCompetitions for index hackathon links (continuing): %s", page, err)
		return nil
	}
	confs := make(map[string]bool, len(competitions))
	for _, competition := range competitions {
		if competition == nil || competition.Visibility != getters.CompetitionVisibilityPublic || competition.ConferenceID == "" {
			continue
		}
		confs[competition.ConferenceID] = true
	}
	return confs
}

type TicketTmpl struct {
	QRCodeURI string
	Domain    string
	CSS       string
	Type      string
	Conf      *types.Conf
}

func Ticket(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	params := mux.Vars(r)
	ticket := params["ticket"]

	tixType, _ := helpers.GetSessionKey("type", r)
	confRef, _ := helpers.GetSessionKey("conf", r)

	/* make it pretty */
	if tixType == "genpop" {
		tixType = "general"
	}

	conf, err := getters.GetConfByRef(ctx, confRef)
	if err != nil {
		http.Error(w, "Unable to load page, please try again later", http.StatusInternalServerError)
		ctx.Err.Printf("/ticket-pdf unable to load conf! %s", err)
		return
	}

	if conf == nil {
		http.Error(w, "Unable to load page, please try again later", http.StatusInternalServerError)
		ctx.Err.Printf("/ticket-pdf unable to find conf! %s", confRef)
		return
	}

	dataURI, err := ticketQRCodeURI(ctx, ticket)
	if err != nil {
		http.Error(w, "Unable to load page, please try again later", http.StatusInternalServerError)
		ctx.Err.Printf("/ticket-pdf unable to render qr for %s: %s", ticket, err)
		return
	}

	tix := &TicketTmpl{
		QRCodeURI: dataURI,
		CSS:       helpers.MiniCss(),
		Domain:    ctx.Env.GetDomain(),
		Type:      tixType,
		Conf:      conf,
	}

	err = ctx.TemplateCache.ExecuteTemplate(w, "emails/ticket.tmpl", tix)
	if err != nil {
		http.Error(w, "Unable to load page, please try again later", http.StatusInternalServerError)
		ctx.Infos.Printf("/ticket-pdf ExecuteTemplate failed ! %s", err.Error())
	}
}

// TicketPDF renders the same ticket HTML view as /ticket/{ref} but pipes
// it through headless Chrome to produce a downloadable PDF. Used by the
// dashboard "Download ticket" button so users get a saveable file
// instead of a browser tab they have to print themselves.
func TicketPDF(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	ticket := mux.Vars(r)["ticket"]
	tixType := r.URL.Query().Get("type")
	confRef := r.URL.Query().Get("conf")

	// Build the internal URL chrome will fetch — same URL pattern as the
	// HTML view, just with auto-print disabled (the HTML page is public,
	// no auth needed).
	q := url.Values{}
	if tixType != "" {
		q.Set("type", tixType)
	}
	if confRef != "" {
		q.Set("conf", confRef)
	}
	internalURL := fmt.Sprintf("%s/ticket/%s?%s", ctx.Env.GetURI(), ticket, q.Encode())

	pdfBytes, err := helpers.BuildChromePdf(ctx, &helpers.PDFPage{
		URL:    internalURL,
		Width:  8.5,
		Height: 11,
	})
	if err != nil {
		http.Error(w, "Could not generate ticket PDF", http.StatusInternalServerError)
		ctx.Err.Printf("/ticket/%s/pdf chromedp failed: %s", ticket, err)
		return
	}

	// Friendly filename: ticket-{conf-tag}-{first8ofref}.pdf
	confName := "btcpp"
	if confRef != "" {
		if conf, _ := getters.GetConfByRef(ctx, confRef); conf != nil && conf.Tag != "" {
			confName = conf.Tag
		}
	}
	shortRef := ticket
	if len(shortRef) > 8 {
		shortRef = shortRef[:8]
	}
	filename := fmt.Sprintf("ticket-%s-%s.pdf", confName, shortRef)

	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.Header().Set("Content-Length", strconv.Itoa(len(pdfBytes)))
	w.Write(pdfBytes)
}

// SendCals fans the self-hosted ICS calendar pipeline across every
// scheduled talk for a conf. Replaces the previous Google Calendar
// API call with internal RFC-5545 generation; CalNotif is now the
// "UID:Sequence:Hashbytes" triple maintained by DispatchTalkICSForTalk.
//
// Idempotent: a re-click that doesn't change any talk's start/end/
// title hash will skip emails entirely (no SEQUENCE bump, no
// duplicate invitation in recipients' calendars). Re-running after
// a schedule edit fans out an UPDATE with seq+1.
func SendCals(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	conf, err := helpers.FindConf(r, ctx)
	if err != nil || conf == nil {
		handle404(w, r, ctx)
		return
	}

	talks, err := getters.GetTalksFor(ctx, conf.Tag)
	if err != nil {
		http.Error(w, "Unable to load page, please try again later", http.StatusInternalServerError)
		ctx.Err.Printf("Unable to fetch talks: %s", err.Error())
		return
	}

	for _, talk := range talks {
		if talk.Sched == nil || talk.Sched.End == nil {
			ctx.Err.Printf("Can't send cals for %s talk: no end time??", talk.Name)
			continue
		}
		if err := DispatchTalkICSForTalk(ctx, talk, conf, kindRequest, false); err != nil {
			ctx.Err.Printf("send cals %q: %s", talk.Name, err)
		}
	}
}

func CheckIn(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	switch r.Method {
	case http.MethodGet:
		CheckInGet(w, r, ctx)
		return
	case http.MethodPost:
		limitRequestBody(w, r, maxFormBodyBytes)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
		pin := r.Form.Get("pin")
		if pin != ctx.Env.RegistryPin {
			w.WriteHeader(http.StatusBadRequest)
			err := ctx.TemplateCache.ExecuteTemplate(w, "checkin.tmpl", &CheckInPage{
				NeedsPin: true,
				Msg:      "Wrong pin",
				Year:     helpers.CurrentYear(),
			})
			if err != nil {
				http.Error(w, "Unable to load page, please try again later", http.StatusInternalServerError)
				ctx.Err.Printf("/check-in ExecuteTemplate failed ! %s", err.Error())
				return
			}
			ctx.Err.Print("/check-in wrong pin submitted")
			return
		}

		/* Set pin?? */
		ctx.Session.Put(r.Context(), "pin", pin)
		CheckInGet(w, r, ctx)
	}
}

func CheckInGet(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	w.Header().Set("Cache-Control", "private, no-store")
	/* Check for logged in */
	pin := ctx.Session.GetString(r.Context(), "pin")

	if pin == "" {
		w.Header().Set("x-missing-field", "pin")
		w.WriteHeader(http.StatusBadRequest)
		err := ctx.TemplateCache.ExecuteTemplate(w, "checkin.tmpl", &CheckInPage{
			NeedsPin: true,
			Year:     helpers.CurrentYear(),
		})
		if err != nil {
			http.Error(w, "Unable to load page, please try again later", http.StatusInternalServerError)
			ctx.Err.Printf("/check-in ExecuteTemplate failed ! %s", err.Error())
		}
		return
	}

	if pin != ctx.Env.RegistryPin {
		w.WriteHeader(http.StatusUnauthorized)
		err := ctx.TemplateCache.ExecuteTemplate(w, "checkin.tmpl", &CheckInPage{
			Msg:  "Wrong registration PIN",
			Year: helpers.CurrentYear(),
		})
		if err != nil {
			http.Error(w, "Unable to load page, please try again later", http.StatusInternalServerError)
			ctx.Err.Printf("/check-in ExecuteTemplate failed ! %s", err.Error())
		}
		return
	}

	params := mux.Vars(r)
	ticket := params["ticket"]

	tix_type, ok, err := getters.CheckIn(ctx, ticket)
	if !ok && err != nil {
		http.Error(w, "Unable to load page, please try again later", http.StatusInternalServerError)
		ctx.Err.Printf("Unable to check-in %s: %s", ticket, err.Error())
		return
	}

	var msg string
	if err != nil {
		msg = err.Error()
		ctx.Infos.Println("check-in problem:", msg)
	}
	if flash := strings.TrimSpace(r.URL.Query().Get("msg")); flash != "" {
		if msg != "" {
			msg += " "
		}
		msg += flash
	}
	checkInDetails, detailsErr := getters.GetRegistrationCheckIn(ctx, ticket)
	if detailsErr != nil {
		ctx.Err.Printf("/check-in/%s registration details: %s", ticket, detailsErr)
	} else {
		tix_type = checkInDetails.TicketType
	}
	merchPickups, pickupErr := getters.ListShopPickupsForTicket(ctx, ticket)
	if pickupErr != nil {
		ctx.Err.Printf("/check-in/%s merch pickups: %s", ticket, pickupErr)
		msg = strings.TrimSpace(msg + " Could not load merch pickups.")
	}
	page := &CheckInPage{
		TicketType:   tix_type,
		TicketRef:    ticket,
		Msg:          msg,
		MerchPickups: merchPickups,
		Year:         helpers.CurrentYear(),
	}
	if checkInDetails != nil {
		page.AttendeeName = checkInDetails.AttendeeName
		page.AttendeeEmail = checkInDetails.Email
		page.TShirtSize = checkInDetails.TShirtSize
		page.ConferenceTag = checkInDetails.ConferenceTag
		page.ConferenceImage = conferenceArtwork(conferenceForArtwork(ctx, checkInDetails.ConferenceTag), "leading")
		page.CheckInComplete = checkInDetails.CheckedInAt != nil && !checkInDetails.Revoked
		page.ShirtPickedUp = checkInDetails.ShirtPickedUpAt != nil
	}
	if checkInDetails != nil {
		if err := populateCheckInEligibility(r, ctx, page); err != nil {
			http.Error(w, "Unable to load ticket requirements", 500)
			return
		}
	}
	err = ctx.TemplateCache.ExecuteTemplate(w, "checkin.tmpl", page)

	if err != nil {
		http.Error(w, "Unable to load page, please try again later", http.StatusInternalServerError)
		ctx.Err.Printf("/check-in ExecuteTemplate failed ! %s", err.Error())
	}
}

func CheckInPickups(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	pin := ctx.Session.GetString(r.Context(), "pin")
	if pin == "" || pin != ctx.Env.RegistryPin {
		http.Error(w, "check-in pin required", http.StatusUnauthorized)
		return
	}
	limitRequestBody(w, r, maxFormBodyBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	ticket := strings.TrimSpace(mux.Vars(r)["ticket"])
	itemIDs := r.Form["pickup_item_ids"]
	includeConferenceShirt := r.Form.Get("conference_shirt") == "1"
	if err := getters.MarkTicketPickups(ctx, ticket, itemIDs, includeConferenceShirt, "check-in"); err != nil {
		ctx.Err.Printf("/check-in/%s/pickups: %s", ticket, err)
		http.Redirect(w, r, "/check-in/"+url.PathEscape(ticket)+"?msg="+url.QueryEscape(err.Error()), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/check-in/"+url.PathEscape(ticket)+"?msg="+url.QueryEscape("Selected items marked picked up."), http.StatusSeeOther)
}

func CheckInMerchPickup(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	pin := ctx.Session.GetString(r.Context(), "pin")
	if pin == "" || pin != ctx.Env.RegistryPin {
		http.Error(w, "check-in pin required", http.StatusUnauthorized)
		return
	}
	ticket := strings.TrimSpace(mux.Vars(r)["ticket"])
	itemID := strings.TrimSpace(mux.Vars(r)["itemID"])
	if itemID == "" {
		http.Redirect(w, r, "/check-in/"+url.PathEscape(ticket), http.StatusSeeOther)
		return
	}
	if err := getters.MarkTicketPickups(ctx, ticket, []string{itemID}, false, "check-in"); err != nil {
		ctx.Err.Printf("/check-in/%s/merch/%s: %s", ticket, itemID, err)
		http.Redirect(w, r, "/check-in/"+url.PathEscape(ticket)+"?msg="+url.QueryEscape("Could not mark merch pickup."), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/check-in/"+url.PathEscape(ticket)+"?msg="+url.QueryEscape("Merch pickup marked complete."), http.StatusSeeOther)
}

func DevCheckInPreviewIndex(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	if ctx.Env.Prod {
		handle404(w, r, ctx)
		return
	}
	previews, err := getters.ListDevRegistrationCheckInPreviews(ctx)
	if err != nil {
		http.Error(w, "Unable to load check-in previews", http.StatusInternalServerError)
		ctx.Err.Printf("/dev/check-in previews: %s", err)
		return
	}
	rows := make([]*DevCheckInPreviewRow, 0, len(previews))
	for _, preview := range previews {
		pickups, pickupErr := getters.ListShopPickupsForTicket(ctx, preview.TicketRef)
		if pickupErr != nil {
			ctx.Err.Printf("/dev/check-in/%s pickup summary: %s", preview.TicketRef, pickupErr)
		}
		pending, completed := 0, 0
		if preview.TShirtSize != "" {
			if preview.ShirtPickedUpAt == nil {
				pending++
			} else {
				completed++
			}
		}
		for _, pickup := range pickups {
			if pickup.Status == types.ShopItemStatusFulfilled {
				completed++
			} else {
				pending++
			}
		}
		pickupSummary := "No pickup items"
		switch {
		case pending > 0 && completed > 0:
			pickupSummary = fmt.Sprintf("%d pending · %d complete", pending, completed)
		case pending > 0:
			pickupSummary = fmt.Sprintf("%d pending", pending)
		case completed > 0:
			pickupSummary = fmt.Sprintf("%d complete", completed)
		}
		checkInState := "Ready to scan"
		if preview.CheckedInAt != nil && !preview.Revoked {
			checkInState = "Checked in"
		}
		rows = append(rows, &DevCheckInPreviewRow{
			TicketRef:     preview.TicketRef,
			TicketType:    preview.TicketType,
			TicketLabel:   checkInTicketTypeLabel(preview.TicketType),
			TicketTheme:   checkInTicketTheme(preview.TicketType),
			AttendeeName:  preview.AttendeeName,
			TShirtSize:    preview.TShirtSize,
			PickupSummary: pickupSummary,
			ConferenceTag: preview.ConferenceTag,
			CheckInState:  checkInState,
		})
	}
	if err := ctx.TemplateCache.ExecuteTemplate(w, "dev/checkin_preview.tmpl", &DevCheckInPreviewPage{
		Rows: rows,
		Year: helpers.CurrentYear(),
	}); err != nil {
		http.Error(w, "Unable to load check-in previews", http.StatusInternalServerError)
		ctx.Err.Printf("/dev/check-in template: %s", err)
	}
}

func DevCheckInPreview(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	if ctx.Env.Prod {
		handle404(w, r, ctx)
		return
	}
	ticket := strings.TrimSpace(mux.Vars(r)["ticket"])
	previews, err := getters.ListDevRegistrationCheckInPreviews(ctx)
	if err != nil {
		http.Error(w, "Unable to load check-in preview", http.StatusInternalServerError)
		ctx.Err.Printf("/dev/check-in/%s preview lookup: %s", ticket, err)
		return
	}
	allowed := false
	for _, preview := range previews {
		if preview.TicketRef == ticket {
			allowed = true
			break
		}
	}
	if !allowed {
		handle404(w, r, ctx)
		return
	}
	details, err := getters.GetRegistrationCheckIn(ctx, ticket)
	if err != nil || details.ConferenceTag == "" {
		handle404(w, r, ctx)
		return
	}
	pickups, err := getters.ListShopPickupsForTicket(ctx, ticket)
	if err != nil {
		http.Error(w, "Unable to load pickup preview", http.StatusInternalServerError)
		ctx.Err.Printf("/dev/check-in/%s merch pickups: %s", ticket, err)
		return
	}
	page := &CheckInPage{
		TicketType:      details.TicketType,
		TicketRef:       details.TicketRef,
		Msg:             "Development preview — no check-in or pickup changes will be recorded.",
		AttendeeName:    details.AttendeeName,
		AttendeeEmail:   details.Email,
		TShirtSize:      details.TShirtSize,
		ConferenceTag:   details.ConferenceTag,
		ConferenceImage: conferenceArtwork(conferenceForArtwork(ctx, details.ConferenceTag), "leading"),
		CheckInComplete: details.CheckedInAt != nil && !details.Revoked,
		ShirtPickedUp:   details.ShirtPickedUpAt != nil,
		MerchPickups:    pickups,
		IsPreview:       true,
		Year:            helpers.CurrentYear(),
	}
	if err := populateCheckInEligibility(r, ctx, page); err != nil {
		http.Error(w, "Unable to load ticket requirements", 500)
		return
	}
	if err := ctx.TemplateCache.ExecuteTemplate(w, "checkin.tmpl", page); err != nil {
		http.Error(w, "Unable to load check-in preview", http.StatusInternalServerError)
		ctx.Err.Printf("/dev/check-in/%s template: %s", ticket, err)
	}
}

func ticketMatch(tickets []string, desc string) bool {
	for _, tix := range tickets {
		if strings.Contains(desc, tix) {
			return true
		}
	}

	return false
}

func computeHash(key, id string) string {
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte(id))
	return hex.EncodeToString(mac.Sum(nil))
}

func validHash(key, id, msgMAC string) bool {
	actual := computeHash(key, id)
	return hmac.Equal([]byte(msgMAC), []byte(actual))
}

var decoder = newFormDecoder()

func OpenNodeCallback(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	limitRequestBody(w, r, maxWebhookBodyBytes)
	err := r.ParseForm()
	if err != nil {
		ctx.Err.Printf("Error reading request body: %v", err)
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	var ev ChargeEvent
	decoder.IgnoreUnknownKeys(true)
	err = decoder.Decode(&ev, r.PostForm)
	if err != nil {
		ctx.Err.Printf("Unable to unmarshal: %v", err)
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	/* Check the hashed order is ok */
	if !validHash(ctx.Env.OpenNode.Key, ev.ID, ev.HashedOrder) {
		ctx.Err.Printf("Invalid request from opennode %s %s", ev.ID, ev.HashedOrder)
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	/* Go get the actual event data */
	charge, err := GetCharge(ctx, ev.ID)
	if err != nil {
		var apiErr *openNodeHTTPError
		if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusBadRequest && strings.Contains(apiErr.Body, "checkout does not exist") {
			// OpenNode's webhook simulator signs a synthetic charge ID that
			// cannot be retrieved from the charge API. Acknowledge delivery so
			// the simulator does not retry, but never fulfill a ticket or order.
			ctx.Infos.Printf("Acknowledged OpenNode simulator callback for non-existent charge %s", ev.ID)
			w.WriteHeader(http.StatusOK)
			return
		}
		ctx.Err.Printf("Unable to fetch charge: %s", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	if charge.ID != "" && charge.ID != ev.ID {
		ctx.Err.Printf("OpenNode returned charge %s for callback %s", charge.ID, ev.ID)
		w.WriteHeader(http.StatusBadGateway)
		return
	}

	if charge.Metadata == nil {
		ctx.Err.Printf("OpenNode charge %s has no metadata", ev.ID)
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	// The callback form is only a notification. Trust the charge fetched
	// directly from OpenNode as the authoritative payment state.
	if charge.Status != "paid" {
		if charge.Status == "expired" {
			if err := getters.ReleaseTicketReservation(ctx, charge.Metadata.ReservationID, "opennode", charge.ID); err != nil {
				http.Error(w, "Unable to release ticket reservation", http.StatusInternalServerError)
				return
			}
		}
		ctx.Infos.Printf("User did not complete charge. charge-id: %s callback-status: %s charge-status: %s email: %s conf-ref: %s", ev.ID, ev.Status, charge.Status, charge.Metadata.Email, charge.Metadata.ConfRef)
		w.WriteHeader(http.StatusOK)
		return
	}
	ctx.Infos.Println("opennode charge!", charge)
	if attemptID := strings.TrimSpace(charge.Metadata.ServiceAttemptID); attemptID != "" {
		paymentContext, err := getters.GetServicePaymentContext(ctx, attemptID)
		if err != nil || strings.TrimSpace(charge.Metadata.ServiceOrderID) != paymentContext.OrderID ||
			paymentContext.Quote.Provider != "opennode" || strings.ToUpper(strings.TrimSpace(charge.Metadata.Currency)) != "USD" ||
			int64(fiatValueCents(charge.FiatVal)) != paymentContext.Quote.TotalCents {
			ctx.Err.Printf("opennode Insider callback does not match its service order: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		// Binding here recovers safely when provider creation succeeded but the
		// original response was lost before the reference reached our database.
		if err := getters.BindServicePayment(ctx, attemptID, "opennode", charge.ID); err != nil {
			ctx.Err.Printf("opennode Insider charge %s could not be bound to its payment attempt: %s", charge.ID, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if err := settleInsiderServicePayment(r.Context(), ctx, getters.VerifiedServicePayment{
			AttemptID: attemptID, Provider: "opennode", Reference: charge.ID, EventID: charge.ID,
			Currency: strings.ToUpper(strings.TrimSpace(charge.Metadata.Currency)), TotalCents: int64(fiatValueCents(charge.FiatVal)), PaidAt: time.Now().UTC(),
			SettledSats: charge.Price,
		}); err != nil {
			ctx.Err.Printf("opennode Insider settlement %s: %s", charge.ID, err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		ctx.Infos.Printf("Fulfilled Insider service checkout %s", charge.ID)
		w.WriteHeader(http.StatusOK)
		return
	}
	if charge.Metadata.ShopOrderID != "" && charge.Metadata.ConfRef == "" {
		if err := markOpenNodeShopOrderPaid(ctx, charge); err != nil {
			ctx.Err.Printf("opennode callback: unable to mark shop order %s paid: %s", charge.Metadata.ShopOrderID, err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
		return
	}

	entry := types.Entry{
		ID:            charge.ID,
		ConfRef:       charge.Metadata.ConfRef,
		Total:         int64(charge.FiatVal * 100),
		Currency:      charge.Metadata.Currency,
		Created:       time.Unix(int64(charge.CreatedAt), 0),
		Email:         charge.Metadata.Email,
		DiscountRef:   charge.Metadata.DiscountRef,
		TicketID:      charge.Metadata.TicketID,
		ReservationID: charge.Metadata.ReservationID,
		Locale:        types.RegistrationLocale(charge.Metadata.Locale),
	}

	tixType := types.TicketTypeGeneral
	if charge.Metadata.TicketKind != "" {
		tixType = charge.Metadata.TicketKind
	} else if charge.Metadata.TixLocal {
		tixType = types.TicketTypeLocal
	}
	entry.Items, entry.Total, err = openNodeTicketItems(charge, tixType)
	if err == nil && charge.Metadata.ReservationID != "" && entry.Total+charge.Metadata.AddOnCents != int64(fiatValueCents(charge.FiatVal)) {
		err = fmt.Errorf("ticket payment subtotal does not match the charge")
	}
	if err != nil {
		ctx.Err.Printf("Invalid OpenNode ticket charge %s: %s", charge.ID, err)
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	if len(entry.Items) == 0 {
		ctx.Infos.Println("No valid items bought")
		w.WriteHeader(http.StatusOK)
		return
	}

	existingTickets, err := getters.ListRegistrationsByCheckoutID(ctx, entry.ID)
	if err != nil {
		ctx.Err.Printf("Unable to check existing OpenNode tickets %s: %v", entry.ID, err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	firstFulfillment := len(existingTickets) == 0
	err = getters.AddTickets(ctx, &entry, "opennode")

	if err != nil {
		ctx.Err.Printf("!!! Unable to add ticket %s: %v", err, entry)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	if charge.Metadata.ShopOrderID != "" {
		transitioned, err := getters.MarkShopOrderPaid(ctx, charge.Metadata.ShopOrderID, "opennode", charge.ID, 0, fiatValueCents(charge.FiatVal))
		if err != nil {
			ctx.Err.Printf("opennode callback: unable to mark shop order %s paid: %s", charge.Metadata.ShopOrderID, err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if err := finalizeShopTaxTransaction(ctx, charge.Metadata.ShopOrderID); err != nil {
			ctx.Err.Printf("opennode callback finalize tax %s: %s", charge.Metadata.ShopOrderID, err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if transitioned {
			order, err := getters.GetShopOrderByID(ctx, charge.Metadata.ShopOrderID)
			if err != nil {
				ctx.Err.Printf("opennode callback load receipt order %s: %s", charge.Metadata.ShopOrderID, err)
			} else if err := sendShopReceiptEmail(ctx, order); err != nil {
				ctx.Err.Printf("opennode callback receipt %s: %s", charge.Metadata.ShopOrderID, err)
			}
		}
	}
	if !firstFulfillment {
		ctx.Infos.Printf("OpenNode callback replay already fulfilled charge %s", entry.ID)
		w.WriteHeader(http.StatusOK)
		return
	}

	/* Add to mailing list + schedule mails */
	conf, err := getters.GetConfByRef(ctx, entry.ConfRef)
	if err != nil {
		ctx.Err.Printf("opennode callback: unable to load conf! %s", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}

	if conf == nil {
		ctx.Err.Printf("opennode callback: unable to find conf %s", entry.ConfRef)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	if !types.IsSponsoredTicketType(tixType) {
		err = missives.NewTicketSub(ctx, entry.Email, conf.Tag, tixType, charge.Metadata.Subscribe)
		if err != nil {
			ctx.Err.Printf("!!! Unable to subscribe to newsletter %s: %v", err, entry)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
	}

	recordTicketCartDiscountUsage(ctx, conf, &entry)

	// Increment discount usage counter
	if entry.DiscountRef != "" {
		err = getters.IncrementDiscountUses(ctx, entry.DiscountRef, uint(len(entry.Items)))
		if err != nil {
			ctx.Err.Printf("Failed to increment discount uses: %s", err)
		}
		preDiscountStr := ""
		if charge.Metadata.PreDiscountCents > 0 {
			preDiscountStr = strconv.FormatInt(charge.Metadata.PreDiscountCents, 10)
		}
		recordAffiliateUsageFromCheckout(ctx, conf, &entry, preDiscountStr)
	}

	ctx.Infos.Println("Added ticket!", entry.ID)
	w.WriteHeader(http.StatusOK)
}

func openNodeTicketItems(charge *Charge, ticketType string) ([]types.Item, int64, error) {
	if charge == nil || charge.Metadata == nil {
		return nil, 0, fmt.Errorf("charge metadata is required")
	}
	quantity := charge.Metadata.Quantity
	if quantity <= 0 || quantity > 100 || math.Trunc(quantity) != quantity {
		return nil, 0, fmt.Errorf("invalid ticket quantity %v", quantity)
	}
	ticketTotal := charge.Metadata.TicketTotalCents
	if ticketTotal == 0 {
		ticketTotal = int64(fiatValueCents(charge.FiatVal)) - charge.Metadata.AddOnCents
	}
	if ticketTotal < 0 {
		return nil, 0, fmt.Errorf("add-on amount exceeds charge total")
	}
	count := int64(quantity)
	items := make([]types.Item, 0, count)
	for i := int64(0); i < count; i++ {
		items = append(items, types.Item{
			Total: stripePerTicketAmount(ticketTotal, count, i),
			Desc:  charge.Description,
			Type:  ticketType,
		})
	}
	return items, ticketTotal, nil
}

func markOpenNodeShopOrderPaid(ctx *config.AppContext, charge *Charge) error {
	if charge == nil || charge.Metadata == nil || charge.Metadata.ShopOrderID == "" {
		return fmt.Errorf("missing shop order metadata")
	}
	transitioned, err := getters.MarkShopOrderPaid(ctx, charge.Metadata.ShopOrderID, "opennode", charge.ID, 0, fiatValueCents(charge.FiatVal))
	if err != nil {
		return err
	}
	if !transitioned {
		return finalizeShopTaxTransaction(ctx, charge.Metadata.ShopOrderID)
	}
	if err := finalizeShopTaxTransaction(ctx, charge.Metadata.ShopOrderID); err != nil {
		return err
	}
	order, err := getters.GetShopOrderByID(ctx, charge.Metadata.ShopOrderID)
	if err != nil {
		return err
	}
	return sendShopReceiptEmail(ctx, order)
}

func fiatValueCents(v float64) uint {
	if v <= 0 {
		return 0
	}
	return uint(v*100 + 0.5)
}

func getPrice(pricestr string) (uint, error) {
	price, err := strconv.ParseUint(pricestr, 10, 32)
	return uint(price), err
}

func checkoutDefaultPaymentMethod(r *http.Request) string {
	if r == nil {
		return "btc"
	}
	switch strings.ToLower(strings.TrimSpace(r.URL.Query().Get("payment"))) {
	case "card", "fiat", "stripe":
		return "card"
	}
	switch strings.ToLower(strings.TrimSpace(r.URL.Query().Get("pay"))) {
	case "card", "fiat", "stripe":
		return "card"
	}
	return "btc"
}

func validateCheckoutDiscountPrice(ctx *config.AppContext, conf *types.Conf, tixPrice uint, effectiveCode string, submittedDiscountPrice uint, buyer ...getters.InsiderDiscountBuyer) (string, uint, error) {
	if strings.TrimSpace(effectiveCode) == "" {
		if submittedDiscountPrice != tixPrice {
			return "", tixPrice, fmt.Errorf("checkout price changed; please refresh and try again")
		}
		return "", tixPrice, nil
	}
	currentDiscountPrice, discount, err := getters.CalcDiscount(ctx, conf.Ref, effectiveCode, tixPrice, 1, buyer...)
	if err != nil {
		return "", tixPrice, err
	}
	if discount != nil && discount.InsiderBenefit {
		return "", tixPrice, fmt.Errorf("Use the standard ticket checkout for your Insider benefit.")
	}
	if currentDiscountPrice != submittedDiscountPrice {
		return "", currentDiscountPrice, fmt.Errorf("checkout price changed; please refresh and try again")
	}
	if discount == nil {
		return "", currentDiscountPrice, nil
	}
	return discount.Ref, currentDiscountPrice, nil
}

func HandleDiscount(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	params := mux.Vars(r)
	tixSlug := params["tix"]

	limitRequestBody(w, r, maxFormBodyBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	if r.Form.Get("TicketCart") == "1" {
		conf, tix, _, _, err := determineTixPrice(ctx, tixSlug)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		handleTicketCartDiscount(w, r, ctx, conf, tix, tixSlug)
		return
	}
	discountCode := r.Form.Get("Discount")
	affiliateCode := r.Form.Get("AffiliateCode")
	count, err := getPrice(r.Form.Get("Count"))
	if err != nil || count < 1 {
		count = 1
	}
	discountPrice, err := getPrice(r.Form.Get("DiscountPrice"))
	if err != nil {
		ctx.Err.Printf("/tix/%s/apply-discount massively blew up: %s", tixSlug, err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}

	if tixSlug == "" {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}

	conf, tix, tixPrice, ticketKind, err := determineTixPrice(ctx, tixSlug)
	if err != nil {
		/* FIXME: have this return an error message, not a status code error */
		ctx.Err.Printf("/tix/%s/apply-discount unable to determine tix price: %s", tixSlug, err)
		http.NotFound(w, r)
		return
	}

	// Effective code: typed wins over silent affiliate. The HMAC
	// + recorded discount-ref both follow the effective code.
	effectiveCode, discountLabel, selectionErr := resolveTicketDiscount(ctx, conf, tix, discountCode, affiliateCode, r.Form.Get("OfferCode"))
	var discountRef string
	errStr := ""
	if selectionErr != nil {
		errStr = selectionErr.Error()
		effectiveCode = ""
	}
	if effectiveCode != "" {
		var discount *types.DiscountCode
		discountPrice, discount, err = getters.CalcDiscount(ctx, conf.Ref, effectiveCode, tixPrice, 1, insiderDiscountBuyer(r, ctx, tix))
		if discount != nil {
			discountRef = discount.Ref
		}
		if err != nil {
			ctx.Err.Printf("/tix/%s/apply-discount discount not available: %s", tixSlug, err)
			// Silent affiliate codes that fail validation
			// stay invisible — drop them and proceed at full
			// price rather than surfacing an error the buyer
			// didn't trigger.
			if effectiveCode == affiliateCode && discountCode == "" {
				affiliateCode = ""
				discountPrice = tixPrice
			} else {
				errStr = checkoutMessage(r, conf, "checkout.discount_error")
			}
		}
	} else {
		discountPrice = tixPrice
	}

	w.Header().Set("Content-Type", "text/html")
	err = renderCheckout(w, r, ctx, "tix_details.tmpl", &TixFormPage{
		Conf:            conf,
		OfferCode:       r.Form.Get("OfferCode"),
		DiscountLabel:   discountLabel,
		Tix:             tix,
		TixSlug:         tixSlug,
		TixPrice:        tixPrice,
		Discount:        discountCode,
		AffiliateCode:   affiliateCode,
		DiscountPrice:   discountPrice,
		CardPrice:       cardSurchargePrice(discountPrice, tix.CardSurchargeBPS),
		CardSurcharge:   cardSurchargePrice(discountPrice, tix.CardSurchargeBPS) - discountPrice,
		DiscountRef:     discountRef,
		TicketKind:      ticketKind,
		SponsorCheckout: ticketKind == types.TicketTypeSponsored,
		Err:             errStr,
		HMAC:            calcTixHMAC(ctx, conf, tixPrice, discountPrice, effectiveCode),
		Count:           count,
		Year:            helpers.CurrentYear(),
	}, conf)

	if err != nil {
		http.Error(w, checkoutMessage(r, conf, "checkout.load_error"), http.StatusInternalServerError)
		ctx.Err.Printf("/tix/%s/apply-discount templ exec failed %s", tixSlug, err.Error())
		return
	}
}

func HandleCheckout(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	params := mux.Vars(r)
	tixSlug := params["tix"]

	if tixSlug == "" {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}

	conf, tix, tixPrice, ticketKind, err := determineTixPrice(ctx, tixSlug)
	if err != nil {
		ctx.Err.Printf("/tix/%s/checkout unable to determine tix price: %s", tixSlug, err)
		http.NotFound(w, r)
		return
	}

	inventory, err := getters.TicketInventory(ctx, conf.Ref)
	if err != nil {
		http.Error(w, "Ticket availability is temporarily unavailable", http.StatusServiceUnavailable)
		return
	}
	if r.Method == http.MethodGet && inventory.Remaining(tix, conf.Tickets, time.Now()) == 0 {
		http.Error(w, "This ticket option is no longer available. Please return to the event to choose another ticket.", http.StatusConflict)
		return
	}
	offers, err := getters.ListCheckoutOffers(ctx, conf.Ref, true)
	if err != nil {
		http.Error(w, "Unable to load ticket offers", http.StatusServiceUnavailable)
		return
	}
	// Checkout contains account contact details and must never be shared-cached.
	w.Header().Set("Cache-Control", "private, no-store")
	identity, authErr := auth.Resolve(r, ctx)
	if authErr != nil {
		ctx.Err.Printf("/tix/%s/checkout resolve account: %s", tixSlug, authErr)
		http.Error(w, checkoutMessage(r, conf, "checkout.load_error"), http.StatusServiceUnavailable)
		return
	}
	accountEmail := ""
	accountPerson := ""
	if identity != nil {
		accountPerson = identity.PersonID
		accountEmail = strings.TrimSpace(firstNonEmpty(identity.PrimaryEmail, identity.LoginEmail))
	}

	switch r.Method {
	case http.MethodGet:

		// `?q=` on the checkout URL takes precedence (admin debug
		// flow); otherwise fall back to two parallel session
		// slots that get populated when a visitor lands via a
		// shared link:
		//
		//   - disc:{tag}  → buyer-facing discount code, pre-fills
		//     the visible Discount input + drives the price.
		//   - aff:{tag}   → silent (`%0`) affiliate referral; the
		//     visible Discount stays empty and no "saved $X" line
		//     shows, but a hidden AffiliateCode field carries the
		//     code through the form so checkout still credits the
		//     affiliate.
		//
		// The visible code wins at submit time — see HandleDiscount
		// + the POST branch's effective-code resolution.
		discountCode, _ := helpers.GetSessionKey("q", r)
		if discountCode == "" {
			discountCode = ctx.Session.GetString(r.Context(), discountSessionKey(conf.Tag))
		}
		affiliateCode := ctx.Session.GetString(r.Context(), affiliateSessionKey(conf.Tag))
		if !tix.DiscountsAllowed() {
			discountCode = ""
			affiliateCode = ""
		}

		discountPrice := tixPrice
		var errStr string
		var discountRef string
		// The "effective" code for this render is the visible one
		// when present, else the silent affiliate one. CalcDiscount
		// runs against either — both produce a valid, finalized
		// price (a `%0` affiliate just leaves the price unchanged).
		effective := discountCode
		if effective == "" {
			effective = affiliateCode
		}
		if effective != "" {
			var discount *types.DiscountCode
			discountPrice, discount, err = getters.CalcDiscount(ctx, conf.Ref, effective, tixPrice, 1, getters.InsiderDiscountBuyer{PersonID: accountPerson, StandardTicket: standardInsiderTicket(tix)})
			if err != nil {
				ctx.Err.Printf("/tix/%s/checkout discount not available: %s", tixSlug, err)
				// Silent affiliate codes that fail validation
				// shouldn't show a buyer-facing error — drop
				// the affiliate ref and proceed at full price.
				if effective == affiliateCode && discountCode == "" {
					affiliateCode = ""
					discountPrice = tixPrice
				} else {
					errStr = checkoutMessage(r, conf, "checkout.discount_error")
				}
			}
			if discount != nil {
				discountRef = discount.Ref
			}
		}
		page := &TixFormPage{
			PersonID:        accountPerson,
			AccountEmail:    accountEmail,
			Conf:            conf,
			Offers:          offers,
			Tix:             tix,
			TixSlug:         tixSlug,
			TixPrice:        tixPrice,
			Discount:        discountCode,
			AffiliateCode:   affiliateCode,
			DiscountPrice:   discountPrice,
			CardPrice:       cardSurchargePrice(discountPrice, tix.CardSurchargeBPS),
			CardSurcharge:   cardSurchargePrice(discountPrice, tix.CardSurchargeBPS) - discountPrice,
			DiscountRef:     discountRef,
			TicketKind:      ticketKind,
			SponsorCheckout: ticketKind == types.TicketTypeSponsored,
			Err:             errStr,
			HMAC:            calcTixHMAC(ctx, conf, tixPrice, discountPrice, effective),
			Count:           uint(1),
			Year:            helpers.CurrentYear(),
			PaymentMethod:   checkoutDefaultPaymentMethod(r),
		}
		if err = populateTicketCart(ctx, page, inventory, nil); err != nil {
			http.Error(w, "Unable to load ticket options", http.StatusServiceUnavailable)
			return
		}
		if quoteErr := populateTicketCheckoutAddOns(r.Context(), ctx, page); quoteErr != nil {
			ctx.Err.Printf("/tix/%s/checkout add-on FX quote unavailable: %s", tixSlug, quoteErr)
		}
		ctx.Session.Put(r.Context(), checkoutAddOnsSessionKey(conf.Tag), len(page.AddOnProducts) > 0)
		err = renderCheckout(w, r, ctx, "collect-email.tmpl", page, conf)
		if err != nil {
			http.Error(w, checkoutMessage(r, conf, "checkout.load_error"), http.StatusInternalServerError)
			ctx.Err.Printf("/tix/%s/checkout templ exec failed %s", tixSlug, err.Error())
			return
		}
		return
	case http.MethodPost:
		limitRequestBody(w, r, maxFormBodyBytes)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
		dec := newFormDecoder()
		var form types.TixForm
		err = dec.Decode(&form, r.PostForm)
		if err != nil {
			http.Error(w, checkoutMessage(r, conf, "checkout.load_error"), http.StatusInternalServerError)
			ctx.Err.Printf("/tix/%s/checkout unable to decode form %s", tixSlug, err)
			return
		}

		// A signed-in buyer's displayed delivery address is authoritative;
		// do not let a hidden form field redirect their tickets elsewhere.
		if accountEmail != "" {
			form.Email = accountEmail
		}

		if form.Email == "" || (r.PostForm.Get("TicketCart") != "1" && (form.Count < 1 || form.Count > 8)) {
			http.Redirect(w, r, i18n.CheckoutURL(checkoutLocale(r, conf), fmt.Sprintf("/tix/%s/checkout", tixSlug)), http.StatusSeeOther)
			return
		}

		if r.PostForm.Get("TicketCart") == "1" {
			if form.PaymentMethod != "btc" && form.PaymentMethod != "card" {
				http.Error(w, "Choose a payment method", http.StatusUnprocessableEntity)
				return
			}
			form.CartLines, err = validateTicketCart(ctx, conf, tix, tixSlug, r.PostForm, &form, accountPerson)
			if err != nil {
				http.Error(w, err.Error(), http.StatusUnprocessableEntity)
				return
			}
			form.DiscountRef = ""
		} else {
			// Resolve the effective discount code: the typed one wins
			// over the silent affiliate carry-through. Anyone typing a
			// different code at checkout drops the prior affiliate's
			// credit because the discount-ref written to Stripe
			// metadata follows whichever code is actually applied.
			effectiveCode, discountLabel, selectionErr := resolveTicketDiscount(ctx, conf, tix, form.Discount, form.AffiliateCode, form.OfferCode)
			if selectionErr != nil {
				http.Error(w, selectionErr.Error(), http.StatusUnprocessableEntity)
				return
			}

			/*  Validate HMAC over the effective code (matches the
			 *  HMAC computed on render, which signed over the same
			 *  effective code — typed vs. silent — that resolves on
			 *  this submit). */
			expectedHMAC := calcTixHMAC(ctx, conf, tixPrice, form.DiscountPrice, effectiveCode)
			if !hmac.Equal([]byte(expectedHMAC), []byte(form.HMAC)) {
				ctx.Err.Printf("/tix/%s/checkout hmac mismatch. %s != %s", tixSlug, expectedHMAC, form.HMAC)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}

			discountRef, currentDiscountPrice, err := validateCheckoutDiscountPrice(ctx, conf, tixPrice, effectiveCode, form.DiscountPrice, getters.InsiderDiscountBuyer{PersonID: accountPerson, StandardTicket: standardInsiderTicket(tix)})
			if err != nil {
				ctx.Err.Printf("/tix/%s/checkout discount revalidation failed: %s", tixSlug, err)
				page := &TixFormPage{
					AccountEmail:    accountEmail,
					Conf:            conf,
					Offers:          offers,
					OfferCode:       form.OfferCode,
					DiscountLabel:   discountLabel,
					Tix:             tix,
					TixSlug:         tixSlug,
					TixPrice:        tixPrice,
					Discount:        form.Discount,
					AffiliateCode:   form.AffiliateCode,
					DiscountPrice:   currentDiscountPrice,
					CardPrice:       cardSurchargePrice(currentDiscountPrice, tix.CardSurchargeBPS),
					CardSurcharge:   cardSurchargePrice(currentDiscountPrice, tix.CardSurchargeBPS) - currentDiscountPrice,
					DiscountRef:     "",
					TicketKind:      ticketKind,
					SponsorCheckout: ticketKind == types.TicketTypeSponsored,
					Err:             checkoutMessage(r, conf, "checkout.price_changed"),
					HMAC:            calcTixHMAC(ctx, conf, tixPrice, currentDiscountPrice, effectiveCode),
					Count:           form.Count,
					Year:            helpers.CurrentYear(),
					PaymentMethod:   form.PaymentMethod,
				}
				if quoteErr := populateTicketCheckoutAddOns(r.Context(), ctx, page); quoteErr != nil {
					ctx.Err.Printf("/tix/%s/checkout refreshed add-on FX quote unavailable: %s", tixSlug, quoteErr)
				}
				ctx.Session.Put(r.Context(), checkoutAddOnsSessionKey(conf.Tag), len(page.AddOnProducts) > 0)
				err = renderCheckout(w, r, ctx, "collect-email.tmpl", page, conf)
				if err != nil {
					http.Error(w, checkoutMessage(r, conf, "checkout.load_error"), http.StatusInternalServerError)
					ctx.Err.Printf("/tix/%s/checkout stale discount templ exec failed %s", tixSlug, err.Error())
				}
				return
			}
			form.DiscountRef = discountRef
			// Keep form.Discount in sync with the effective code so
			// downstream Stripe metadata + entry.DiscountRef agree.
			form.Discount = effectiveCode

		}

		ctx.Session.Put(r.Context(), checkoutEmailSessionKey(conf.Tag), strings.ToLower(strings.TrimSpace(form.Email)))

		addOns, addOnTotalCents, addOnQuote, addOnErr := selectedTicketAddOns(ctx, conf, tix, r)
		if addOnErr != nil {
			ctx.Err.Printf("/tix/%s/checkout add-on pricing failed: %s", tixSlug, addOnErr)
			http.Error(w, checkoutMessage(r, conf, "checkout.addons_expired"), http.StatusUnprocessableEntity)
			return
		}
		var shopOrderID string
		var addOnTaxCents uint
		if len(addOns) > 0 {
			taxQuote, taxErr := ticketCheckoutTaxQuote(ctx, conf, tix.Currency, addOns)
			if taxErr != nil {
				ctx.Err.Printf("/tix/%s/checkout calculate add-on tax failed: %s", tixSlug, taxErr)
				http.Error(w, checkoutMessage(r, conf, "checkout.tax_error"), http.StatusUnprocessableEntity)
				return
			}
			addOnTaxCents = taxQuote.SalesTaxAmountCents
			order, err := createTicketAddOnOrder(ctx, conf, tix, &form, ticketKind, form.PaymentMethod, addOns, addOnTotalCents, addOnTaxCents)
			if err != nil {
				ctx.Err.Printf("/tix/%s/checkout create mixed add-on order failed: %s", tixSlug, err)
				http.Error(w, checkoutMessage(r, conf, "checkout.order_error"), http.StatusInternalServerError)
				return
			}
			if order != nil {
				shopOrderID = order.ID
				taxQuote.OrderID = order.ID
				if err := getters.CreateTaxQuote(ctx, *taxQuote); err != nil {
					ctx.Err.Printf("/tix/%s/checkout persist add-on tax failed: %s", tixSlug, err)
					_ = getters.CancelShopOrder(ctx, order.ID, "", "ticket add-on tax quote could not be saved")
					http.Error(w, checkoutMessage(r, conf, "checkout.tax_error"), http.StatusInternalServerError)
					return
				}
			}
		}

		provider := "opennode"
		if form.PaymentMethod == "card" {
			provider = "stripe"
		}
		if len(form.CartLines) > 0 {
			form.ReservationID, err = getters.ReserveTicketCart(ctx, conf, form.CartLines, form.Email, provider)
		} else {
			form.ReservationID, err = getters.ReserveTickets(ctx, conf, tix, form.Count, form.Email, provider)
		}
		if err == nil {
			err = getters.ReserveSeasonDiscounts(ctx, form.ReservationID, form.DiscountRef, form.Count)
			if err != nil {
				_ = getters.ReleaseTicketReservation(ctx, form.ReservationID, provider, "")
			}
		}
		if err != nil {
			if shopOrderID != "" {
				_ = getters.CancelShopOrder(ctx, shopOrderID, "", "ticket option unavailable")
			}
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		if len(form.CartLines) > 0 {
			tix = form.CartLines[0].Ticket
			ticketKind = form.CartLines[0].Kind
		}
		ctx.Session.Put(r.Context(), ticketDetailsReservationKey(conf.Tag), form.ReservationID)
		if form.PaymentMethod == "card" {
			cardPrice := cardSurchargePrice(form.DiscountPrice, tix.CardSurchargeBPS)
			StripeInitWithDiscount(w, r, ctx, conf, tix, cardPrice, tixPrice, form.DiscountPrice, &form, ticketKind, addOns, addOnQuote, addOnTaxCents, shopOrderID)
		} else {
			OpenNodeInit(w, r, ctx, conf, tix, form.DiscountPrice, tixPrice, &form, ticketKind, addOnTotalCents+addOnTaxCents, shopOrderID)
		}
		return
	default:
		http.NotFound(w, r)
		return
	}
}

func OpenNodeInit(w http.ResponseWriter, r *http.Request, ctx *config.AppContext, conf *types.Conf, tix *types.ConfTicket, tixPrice, preDiscountPrice uint, tixForm *types.TixForm, ticketKind string, addOnTotalCents uint, shopOrderID string) {
	payment, err := getters.InitOpenNodeCheckout(ctx, tixPrice, preDiscountPrice, tix, conf, ticketKind, tixForm.Count, tixForm.Email, tixForm.DiscountRef, tixForm.Subscribe, addOnTotalCents, shopOrderID, checkoutLocale(r, conf), tixForm.ReservationID)

	if err != nil {
		if _, rejected := err.(*getters.TicketPaymentRejected); rejected {
			if releaseErr := getters.ReleaseTicketReservation(ctx, tixForm.ReservationID, "opennode", ""); releaseErr != nil {
				ctx.Err.Printf("release ticket reservation %s: %s", tixForm.ReservationID, releaseErr)
			}
		} else {
			ctx.Err.Printf("ticket reservation %s retained after uncertain provider creation", tixForm.ReservationID)
		}
		if shopOrderID != "" {
			if cancelErr := getters.CancelShopOrder(ctx, shopOrderID, "", "OpenNode checkout could not start"); cancelErr != nil {
				ctx.Err.Printf("release mixed OpenNode order %s: %s", shopOrderID, cancelErr)
			}
		}
		http.Error(w, checkoutMessage(r, conf, "checkout.payment_error"), http.StatusInternalServerError)
		ctx.Err.Printf("opennode payment init failed: %s", err.Error())
		return
	}

	if err := getters.AttachTicketPayment(ctx, tixForm.ReservationID, payment.ID); err != nil {
		ctx.Err.Printf("attach ticket payment %s: %s", tixForm.ReservationID, err)
	}
	/* FIXME: v2: implement on-site btc checkout */
	/* for now we go ahead and just redirect to opennode, see you latrrr */
	http.Redirect(w, r, payment.HostedCheckoutURL, http.StatusSeeOther)
}

func cardSurchargePrice(basePrice, surchargeBPS uint) uint {
	if basePrice == 0 {
		return 0
	}
	if surchargeBPS == 0 {
		surchargeBPS = 1000
	}
	return uint((uint64(basePrice)*uint64(10000+surchargeBPS) + 9999) / 10000)
}

func stripePerTicketAmount(lineTotal int64, quantity int64, index int64) int64 {
	if quantity <= 0 {
		return lineTotal
	}
	amount := lineTotal / quantity
	remainder := lineTotal % quantity
	if remainder > 0 && index < remainder {
		amount++
	}
	return amount
}

func ticketStripeTaxCode(tix *types.ConfTicket) string {
	if tix == nil || strings.TrimSpace(tix.StripeTaxCode) == "" {
		return types.StripeTaxCodeNontaxable
	}
	return strings.TrimSpace(tix.StripeTaxCode)
}

func StripeInitWithDiscount(w http.ResponseWriter, r *http.Request, ctx *config.AppContext, conf *types.Conf, tix *types.ConfTicket, tixPrice, preDiscountPrice, discountedBasePrice uint, form *types.TixForm, ticketKind string, addOns []*shopCartItem, addOnQuote *ticketAddOnQuotePayload, salesTaxCents uint, shopOrderID string) {
	if ticketKind == "" {
		ticketKind = types.TicketTypeGeneral
	}
	domain := ctx.Env.GetURI()
	language := checkoutLocale(r, conf)
	priceAsCents := int64(tixPrice * 100)
	eventName := conferenceCatalog.Content(conf.Tag, language, conf.Desc)
	confDesc, messageErr := conferenceCatalog.Message(language, "checkout.provider_description", map[string]any{"Count": form.Count, "Event": eventName})
	if messageErr != nil {
		http.Error(w, checkoutMessage(r, conf, "checkout.payment_error"), http.StatusInternalServerError)
		return
	}
	metadata := make(map[string]string)
	metadata["conf-tag"] = conf.Tag
	metadata["locale"] = language
	metadata["conf-ref"] = conf.Ref
	metadata["tix-id"] = tix.ID
	metadata["ticket-reservation-id"] = form.ReservationID
	metadata["discount-ref"] = form.DiscountRef
	metadata["subscribe"] = fmt.Sprintf("%t", form.Subscribe)
	// Pre-discount per-ticket price in cents — webhook reads this
	// to compute originalCents (× ticket count) for the affiliate
	// math. Sourced from the original tier price (USD / BTC / Local)
	// the buyer selected, NOT the `tixPrice` arg, because callers pass
	// tixPrice = form.DiscountPrice (the *post*-discount value).
	metadata["pre-discount-cents"] = strconv.FormatInt(int64(preDiscountPrice)*100, 10)
	metadata["discounted-base-cents"] = strconv.FormatInt(int64(discountedBasePrice)*100, 10)
	metadata["card-surcharge-cents"] = strconv.FormatInt((int64(tixPrice)-int64(discountedBasePrice))*100, 10)
	metadata["sales-tax-cents"] = strconv.FormatUint(uint64(salesTaxCents), 10)
	metadata["payment-method"] = "card"
	metadata["ticket-kind"] = ticketKind
	if shopOrderID != "" {
		metadata["checkout-kind"] = types.ShopCheckoutKindMixed
		metadata["shop-order-id"] = shopOrderID
	}
	if addOnQuote != nil && addOnQuote.QuoteID != "" {
		metadata["merch-fx-quote"] = addOnQuote.QuoteID
		for sourceCurrency, rate := range addOnQuote.Rates {
			if sourceCurrency == addOnQuote.TargetCurrency {
				continue
			}
			metadata["merch-fx-source"] = strings.ToUpper(sourceCurrency)
			metadata["merch-fx-rate"] = strconv.FormatFloat(rate, 'g', -1, 64)
			break
		}
	}
	if ticketKind == types.TicketTypeLocal {
		metadata["tix-local"] = "yes"
	}
	ticketProductMetadata := make(map[string]string, len(metadata)+1)
	for key, value := range metadata {
		ticketProductMetadata[key] = value
	}
	ticketProductMetadata["line-kind"] = "ticket"
	lineItems := []*stripe.CheckoutSessionLineItemParams{
		{
			PriceData: &stripe.CheckoutSessionLineItemPriceDataParams{
				ProductData: &stripe.CheckoutSessionLineItemPriceDataProductDataParams{
					Description: stripe.String(confDesc),
					Name:        stripe.String(eventName),
					Metadata:    ticketProductMetadata,
					TaxCode:     stripe.String(ticketStripeTaxCode(tix)),
				},
				TaxBehavior: stripe.String("exclusive"),
				UnitAmount:  stripe.Int64(priceAsCents),
				Currency:    stripe.String(tix.Currency),
			},
			Quantity: stripe.Int64(int64(form.Count)),
		},
	}
	if len(form.CartLines) > 0 {
		lineItems = nil
		metadata["discount-ref"] = ""
		metadata["pre-discount-cents"] = "0"
		metadata["discounted-base-cents"] = "0"
		metadata["card-surcharge-cents"] = "0"
		metadata["ticket-kind"] = types.TicketTypeGeneral
		for _, line := range form.CartLines {
			lineItems = append(lineItems, &stripe.CheckoutSessionLineItemParams{
				PriceData: &stripe.CheckoutSessionLineItemPriceDataParams{
					ProductData: &stripe.CheckoutSessionLineItemPriceDataProductDataParams{Name: stripe.String(eventName + " — " + line.Title), TaxCode: stripe.String(ticketStripeTaxCode(line.Ticket)), Metadata: map[string]string{"line-kind": "ticket", "tix-id": line.TicketID, "ticket-kind": line.Kind}},
					TaxBehavior: stripe.String("exclusive"), UnitAmount: stripe.Int64(int64(line.UnitCents)), Currency: stripe.String(strings.ToLower(line.Currency)),
				}, Quantity: stripe.Int64(int64(line.Quantity)),
			})
		}
	}
	for _, item := range addOns {
		if item == nil || item.Product == nil || item.Variant == nil {
			continue
		}
		productData := &stripe.CheckoutSessionLineItemPriceDataProductDataParams{
			Name:        stripe.String(item.Product.Name),
			Description: stripe.String("MERCH:" + item.Variant.SKU),
			Metadata: map[string]string{
				"line-kind":     "merch",
				"shop-order-id": shopOrderID,
				"variant-id":    item.Variant.ID,
			},
			TaxCode: stripe.String(firstNonEmpty(item.Product.StripeTaxCode, types.StripeTaxCodeTangibleGood)),
		}
		lineItems = append(lineItems, &stripe.CheckoutSessionLineItemParams{
			PriceData: &stripe.CheckoutSessionLineItemPriceDataParams{
				ProductData: productData,
				TaxBehavior: stripe.String("exclusive"),
				UnitAmount:  stripe.Int64(int64(item.UnitPriceCents)),
				Currency:    stripe.String(strings.ToLower(tix.Currency)),
			},
			Quantity: stripe.Int64(int64(item.Qty)),
		})
	}
	if salesTaxCents > 0 {
		lineItems = append(lineItems, &stripe.CheckoutSessionLineItemParams{
			PriceData: &stripe.CheckoutSessionLineItemPriceDataParams{
				ProductData: &stripe.CheckoutSessionLineItemPriceDataProductDataParams{
					Name:        stripe.String(checkoutMessage(r, conf, "checkout.sales_tax")),
					Description: stripe.String(checkoutMessage(r, conf, "checkout.tax_done")),
					Metadata:    map[string]string{"line-kind": "tax", "shop-order-id": shopOrderID},
				},
				UnitAmount: stripe.Int64(int64(salesTaxCents)),
				Currency:   stripe.String(strings.ToLower(tix.Currency)),
			},
			Quantity: stripe.Int64(1),
		})
	}
	params := &stripe.CheckoutSessionParams{
		CustomerEmail: stripe.String(form.Email),
		LineItems:     lineItems,
		Metadata:      metadata,
		Mode:          stripe.String(string(stripe.CheckoutSessionModePayment)),
		SuccessURL:    stripe.String(domain + "/" + conf.Tag + "/success?lang=" + language + "&session_id={CHECKOUT_SESSION_ID}"),
		CancelURL:     stripe.String(domain + conferenceCatalog.URL(language, "/"+conf.Tag)),
		Locale:        stripe.String(language),
		AutomaticTax:  &stripe.CheckoutSessionAutomaticTaxParams{Enabled: stripe.Bool(false)},
		ExpiresAt:     stripe.Int64(time.Now().Add(types.ShopCheckoutSessionTTL).Unix()),
	}
	if form.ReservationID != "" {
		params.SetIdempotencyKey(form.ReservationID)
	}
	s, err := session.New(params)
	if err != nil {
		if rejected, ok := err.(*stripe.Error); ok && rejected.HTTPStatusCode >= 400 && rejected.HTTPStatusCode < 500 && rejected.HTTPStatusCode != 409 {
			if releaseErr := getters.ReleaseTicketReservation(ctx, form.ReservationID, "stripe", ""); releaseErr != nil {
				ctx.Err.Printf("release ticket reservation %s: %s", form.ReservationID, releaseErr)
			}
		} else {
			ctx.Err.Printf("ticket reservation %s retained after uncertain provider creation", form.ReservationID)
		}
		if shopOrderID != "" {
			if cancelErr := getters.CancelShopOrder(ctx, shopOrderID, "", "Stripe checkout could not start"); cancelErr != nil {
				ctx.Err.Printf("release mixed Stripe order %s: %s", shopOrderID, cancelErr)
			}
		}
		ctx.Err.Printf("!!! Unable to create stripe session: %s", err)
		http.Error(w, checkoutMessage(r, conf, "checkout.payment_error"), http.StatusInternalServerError)
		return
	}

	if err := getters.AttachTicketPayment(ctx, form.ReservationID, s.ID); err != nil {
		ctx.Err.Printf("attach ticket payment %s: %s", form.ReservationID, err)
	}
	http.Redirect(w, r, s.URL, http.StatusSeeOther)
}

func StripeInit(w http.ResponseWriter, r *http.Request, ctx *config.AppContext, conf *types.Conf, tix *types.ConfTicket, tixPrice uint) {

	domain := ctx.Env.GetURI()
	priceAsCents := int64(tixPrice * 100)
	confDesc := fmt.Sprintf("1 ticket for the %s", conf.Desc)
	metadata := make(map[string]string)
	metadata["conf-tag"] = conf.Tag
	metadata["conf-ref"] = conf.Ref
	metadata["tix-id"] = tix.ID
	metadata["pre-discount-cents"] = strconv.FormatInt(priceAsCents, 10)
	if tixPrice == tix.Local {
		metadata["tix-local"] = "yes"
	}
	params := &stripe.CheckoutSessionParams{
		LineItems: []*stripe.CheckoutSessionLineItemParams{
			{
				PriceData: &stripe.CheckoutSessionLineItemPriceDataParams{
					ProductData: &stripe.CheckoutSessionLineItemPriceDataProductDataParams{
						Description: stripe.String(confDesc),
						Name:        stripe.String(conf.Desc),
						Metadata:    metadata,
						TaxCode:     stripe.String(ticketStripeTaxCode(tix)),
					},
					TaxBehavior: stripe.String("exclusive"),
					UnitAmount:  stripe.Int64(priceAsCents),
					Currency:    stripe.String(tix.Currency),
				},
				Quantity: stripe.Int64(1),
			}},
		Metadata:            metadata,
		Mode:                stripe.String(string(stripe.CheckoutSessionModePayment)),
		SuccessURL:          stripe.String(domain + "/" + conf.Tag + "/success?session_id={CHECKOUT_SESSION_ID}"),
		CancelURL:           stripe.String(domain + "/" + conf.Tag),
		AutomaticTax:        &stripe.CheckoutSessionAutomaticTaxParams{Enabled: stripe.Bool(false)},
		AllowPromotionCodes: stripe.Bool(true),
	}

	s, err := session.New(params)
	if err != nil {
		ctx.Err.Printf("!!! Unable to create stripe session: %s", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}

	http.Redirect(w, r, s.URL, http.StatusSeeOther)
}

func stripeCheckoutShopAmounts(checkout *stripe.CheckoutSession) (uint, uint) {
	if checkout == nil {
		return 0, 0
	}
	tax := uint(0)
	if checkout.TotalDetails != nil {
		tax = stripeAmountToUint(checkout.TotalDetails.AmountTax)
	}
	return tax, stripeAmountToUint(checkout.AmountTotal)
}

func stripeCheckoutNewsletterOptIn(metadata map[string]string) bool {
	subscribe, err := strconv.ParseBool(strings.TrimSpace(metadata["subscribe"]))
	return err == nil && subscribe
}

type stripeCheckoutEvent struct {
	stripe.CheckoutSession
	// ShippingDetails preserves compatibility with webhook endpoints that still
	// serialize Checkout Sessions using the pre-Basil top-level field.
	ShippingDetails *stripe.ShippingDetails `json:"shipping_details"`
}

func stripeCheckoutShippingAddress(checkout *stripeCheckoutEvent) *types.ShopAddress {
	if checkout == nil {
		return nil
	}
	var details *stripe.ShippingDetails
	if checkout.CollectedInformation != nil && checkout.CollectedInformation.ShippingDetails != nil {
		collected := checkout.CollectedInformation.ShippingDetails
		details = &stripe.ShippingDetails{
			Address: collected.Address,
			Name:    collected.Name,
			Phone:   checkout.CollectedInformation.Phone,
		}
	} else {
		details = checkout.ShippingDetails
	}
	if details == nil || details.Address == nil {
		return nil
	}
	address := details.Address
	return &types.ShopAddress{
		Name:       details.Name,
		Line1:      address.Line1,
		Line2:      address.Line2,
		City:       address.City,
		Region:     address.State,
		PostalCode: address.PostalCode,
		Country:    address.Country,
		Phone:      details.Phone,
	}
}

func stripeAmountToUint(amount int64) uint {
	if amount <= 0 {
		return 0
	}
	return uint(amount)
}

func StripeCallback(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	const MaxBodyBytes = int64(65536)
	r.Body = http.MaxBytesReader(w, r.Body, MaxBodyBytes)
	payload, err := ioutil.ReadAll(r.Body)
	if err != nil {
		ctx.Err.Printf("Error reading request body: %v", err)
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}

	event, err := webhook.ConstructEventWithOptions(
		payload,
		r.Header.Get("Stripe-Signature"),
		ctx.Env.StripeEndpointSec,
		webhook.ConstructEventOptions{IgnoreAPIVersionMismatch: true},
	)

	if err != nil {
		ctx.Err.Println("Error verifying webhook sig", err)
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	if handled, refundErr := handleServiceStripeRefundEvent(r.Context(), ctx, event); handled {
		if refundErr != nil {
			ctx.Err.Printf("Stripe refund event %s requires retry", event.ID)
			w.WriteHeader(http.StatusServiceUnavailable)
		} else {
			w.WriteHeader(http.StatusOK)
		}
		return
	}
	event, err = normalizeStripeInvoiceEvent(r.Context(), event, stripeInvoice.Get)
	if err != nil {
		ctx.Err.Printf("Stripe invoice event %s needs lookup retry", event.ID)
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	if handled, err := handleServiceStripeEvent(r.Context(), ctx, event); handled {

		if err != nil {
			ctx.Err.Printf("Service Stripe event %s requires retry", event.ID)
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
		return
	}

	if handled, err := handleAlertsStripeEvent(r.Context(), ctx, event); handled {
		if err != nil {
			ctx.Err.Printf("Alerts Stripe event %s: %v", event.ID, err)
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
		return
	}

	switch event.Type {
	case "checkout.session.expired":
		var checkout stripeCheckoutEvent
		if err := json.Unmarshal(event.Data.Raw, &checkout); err != nil {
			ctx.Err.Printf("Error parsing expired Stripe checkout: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if attemptID := checkout.Metadata["service-attempt-id"]; attemptID != "" {
			payment, e := getters.GetServicePaymentContext(ctx, attemptID)
			if e != nil || payment.OrderID != checkout.Metadata["service-order-id"] || payment.Quote.Provider != "stripe" || payment.Quote.TotalCents != checkout.AmountTotal {
				http.Error(w, "Invalid expired checkout", 400)
				return
			}
			if payment.Quote.ProductCode == "seasonpass.2027" {
				if event.Livemode != ctx.Env.Prod || checkout.Livemode != ctx.Env.Prod || checkout.Mode != "payment" || checkout.Currency != "usd" || checkout.Metadata["checkout-kind"] != "service" {
					http.Error(w, "Invalid payment session", 400)
					return
				}
				if e = getters.BindServicePayment(ctx, attemptID, "stripe", checkout.ID); e != nil {
					http.Error(w, "Unable to verify expired checkout", 500)
					return
				}
				if e = getters.ExpireSeasonPassAttempt(ctx, attemptID, "stripe", checkout.ID); e != nil {
					http.Error(w, "Unable to expire checkout", 500)
					return
				}
				w.WriteHeader(http.StatusOK)
				return
			}
		}
		if err := getters.ReleaseTicketReservation(ctx, checkout.Metadata["ticket-reservation-id"], "stripe", checkout.ID); err != nil {
			http.Error(w, "Unable to release ticket reservation", http.StatusInternalServerError)
			return
		}

		orderID := strings.TrimSpace(checkout.Metadata["shop-order-id"])
		if orderID != "" {
			order, err := getters.GetShopOrderByID(ctx, orderID)
			if err != nil {
				ctx.Err.Printf("Stripe expired checkout load order %s: %s", orderID, err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			if order.Status == types.ShopOrderStatusPending {
				if err := getters.CancelShopOrder(ctx, orderID, "", "Stripe checkout session expired"); err != nil {
					ctx.Err.Printf("Stripe expired checkout release order %s: %s", orderID, err)
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
			}
		}
		w.WriteHeader(http.StatusOK)
		return
	case "checkout.session.completed":
		var checkout stripeCheckoutEvent
		err := json.Unmarshal(event.Data.Raw, &checkout)
		if err != nil {
			ctx.Err.Printf("Error parsing webhook JSON: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if attemptID := strings.TrimSpace(checkout.Metadata["service-attempt-id"]); attemptID != "" {
			if checkout.PaymentStatus != stripe.CheckoutSessionPaymentStatusPaid {
				ctx.Infos.Printf("Stripe Insider checkout %s completed without final payment", checkout.ID)
				w.WriteHeader(http.StatusOK)
				return
			}
			paymentContext, err := getters.GetServicePaymentContext(ctx, attemptID)
			if err != nil || strings.TrimSpace(checkout.Metadata["service-order-id"]) != paymentContext.OrderID ||
				paymentContext.Quote.Provider != "stripe" || strings.ToUpper(string(checkout.Currency)) != "USD" ||
				checkout.AmountTotal != paymentContext.Quote.TotalCents {
				ctx.Err.Printf("Stripe Insider checkout %s does not match its service order: %v", checkout.ID, err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if paymentContext.Quote.ProductCode == "seasonpass.2027" && (event.Livemode != ctx.Env.Prod || checkout.Livemode != ctx.Env.Prod || checkout.Mode != "payment" || checkout.Metadata["checkout-kind"] != "service") {
				http.Error(w, "Invalid payment session", 400)
				return
			}
			// The signed webhook can repair a missing reference left by an
			// ambiguous checkout-creation response.
			if err := getters.BindServicePayment(ctx, attemptID, "stripe", checkout.ID); err != nil {
				ctx.Err.Printf("Stripe Insider checkout %s could not be bound to its payment attempt: %s", checkout.ID, err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if err := settleInsiderServicePayment(r.Context(), ctx, getters.VerifiedServicePayment{
				AttemptID: attemptID, Provider: "stripe", Reference: checkout.ID, EventID: event.ID,
				Currency: strings.ToUpper(string(checkout.Currency)), TotalCents: checkout.AmountTotal,
				PaidAt: time.Unix(event.Created, 0).UTC(),
			}); err != nil {
				ctx.Err.Printf("Stripe Insider settlement %s: %s", checkout.ID, err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			ctx.Infos.Printf("Fulfilled Insider service checkout %s", checkout.ID)
			w.WriteHeader(http.StatusOK)
			return
		}

		if checkout.Metadata["checkout-kind"] == types.ShopCheckoutKindMerch {
			orderID := strings.TrimSpace(checkout.Metadata["shop-order-id"])
			if orderID == "" {
				ctx.Err.Printf("Stripe merch callback missing shop-order-id")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			salesTaxAmount, total := stripeCheckoutShopAmounts(&checkout.CheckoutSession)
			if address := stripeCheckoutShippingAddress(&checkout); address != nil {
				if err := getters.UpsertShopOrderShippingAddress(ctx, orderID, address); err != nil {
					ctx.Err.Printf("Stripe merch callback save shipping address %s: %s", orderID, err)
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
			}
			transitioned, err := getters.MarkShopOrderPaid(ctx, orderID, "stripe", checkout.ID, salesTaxAmount, total)
			if err != nil {
				ctx.Err.Printf("Stripe merch callback mark paid %s: %s", orderID, err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			if err := finalizeShopTaxTransaction(ctx, orderID); err != nil {
				ctx.Err.Printf("Stripe merch callback finalize tax %s: %s", orderID, err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			if transitioned {
				order, err := getters.GetShopOrderByID(ctx, orderID)
				if err != nil {
					ctx.Err.Printf("Stripe merch callback load receipt order %s: %s", orderID, err)
				} else if err := sendShopReceiptEmail(ctx, order); err != nil {
					ctx.Err.Printf("Stripe merch callback receipt %s: %s", orderID, err)
				}
			}
			ctx.Infos.Printf("Marked merch order %s paid via Stripe", orderID)
			w.WriteHeader(http.StatusOK)
			return
		}

		confRef, ok := checkout.Metadata["conf-ref"]
		if !ok {
			ctx.Infos.Println("No conf-ref present")
			w.WriteHeader(http.StatusBadRequest)
			return
		}

		conf, err := getters.GetConfByRef(ctx, confRef)
		if err != nil {
			ctx.Err.Printf("Stripe callback: unable to load conf! %s", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if conf == nil {
			ctx.Err.Printf("Couldn't find conf %s", confRef)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}

		discountRef, _ := checkout.Metadata["discount-ref"]

		entry := types.Entry{
			ID:          checkout.ID,
			Locale:      types.RegistrationLocale(checkout.Metadata["locale"]),
			ConfRef:     conf.Ref,
			Total:       checkout.AmountTotal,
			Currency:    string(checkout.Currency),
			Created:     time.Unix(checkout.Created, 0).UTC(),
			Email:       checkout.CustomerDetails.Email,
			DiscountRef: discountRef,
		}

		itemParams := &stripe.CheckoutSessionListLineItemsParams{
			Session: stripe.String(checkout.ID),
		}
		itemParams.AddExpand("data.price.product")

		tixType := checkout.Metadata["ticket-kind"]
		if tixType == "" {
			if _, isLocal := checkout.Metadata["tix-local"]; isLocal {
				tixType = types.TicketTypeLocal
			} else {
				tixType = types.TicketTypeGeneral
			}
		}
		items := session.ListLineItems(itemParams)
		var checkoutLineItems []*stripe.LineItem
		for items.Next() {
			checkoutLineItems = append(checkoutLineItems, items.LineItem())
		}
		entry.Items, entry.Total = stripeTicketItems(checkoutLineItems, tixType)

		if err := items.Err(); err != nil {
			ctx.Err.Println(err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}

		if len(entry.Items) == 0 {
			ctx.Infos.Println("No valid items bought")
			w.WriteHeader(http.StatusOK)
			return
		}

		entry.TicketID = checkout.Metadata["tix-id"]
		entry.ReservationID = checkout.Metadata["ticket-reservation-id"]
		err = getters.AddTickets(ctx, &entry, "stripe")

		if err != nil {
			ctx.Err.Printf("!!! Unable to add ticket: %v", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		ctx.Infos.Printf("Added %d tickets!!", len(entry.Items))
		if shopOrderID := strings.TrimSpace(checkout.Metadata["shop-order-id"]); shopOrderID != "" {
			salesTaxAmount, total := stripeCheckoutShopAmounts(&checkout.CheckoutSession)
			if address := stripeCheckoutShippingAddress(&checkout); address != nil {
				if err := getters.UpsertShopOrderShippingAddress(ctx, shopOrderID, address); err != nil {
					ctx.Err.Printf("Stripe mixed checkout save shipping address %s: %s", shopOrderID, err)
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
			}
			transitioned, err := getters.MarkShopOrderPaid(ctx, shopOrderID, "stripe", checkout.ID, salesTaxAmount, total)
			if err != nil {
				ctx.Err.Printf("Stripe mixed checkout mark shop order paid %s: %s", shopOrderID, err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			if err := finalizeShopTaxTransaction(ctx, shopOrderID); err != nil {
				ctx.Err.Printf("Stripe mixed checkout finalize tax %s: %s", shopOrderID, err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			if transitioned {
				order, err := getters.GetShopOrderByID(ctx, shopOrderID)
				if err != nil {
					ctx.Err.Printf("Stripe mixed checkout load receipt order %s: %s", shopOrderID, err)
				} else if err := sendShopReceiptEmail(ctx, order); err != nil {
					ctx.Err.Printf("Stripe mixed checkout receipt %s: %s", shopOrderID, err)
				}
			}
		}

		recordTicketCartDiscountUsage(ctx, conf, &entry)

		// Increment discount usage counter
		if entry.DiscountRef != "" {
			err = getters.IncrementDiscountUses(ctx, entry.DiscountRef, uint(len(entry.Items)))
			if err != nil {
				ctx.Err.Printf("Failed to increment discount uses: %s", err)
			}
			affiliateEntry := entry
			if discountedBaseCents, err := strconv.ParseInt(strings.TrimSpace(checkout.Metadata["discounted-base-cents"]), 10, 64); err == nil && discountedBaseCents > 0 {
				affiliateEntry.Total = discountedBaseCents * int64(len(entry.Items))
			}
			recordAffiliateUsageFromCheckout(ctx, conf, &affiliateEntry, checkout.Metadata["pre-discount-cents"])
		}

		/* Add to mailing list + send mails */
		if !types.IsSponsoredTicketType(tixType) {
			err = missives.NewTicketSub(ctx, entry.Email, conf.Tag, tixType, stripeCheckoutNewsletterOptIn(checkout.Metadata))
			if err != nil {
				ctx.Err.Printf("!!! Unable to subscribe to newsletter %s: %v", err, entry)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
		}

	default:
		ctx.Infos.Printf("Unhandled event type: %s", event.Type)
	}

	w.WriteHeader(http.StatusOK)
}

func stripeTicketItems(lineItems []*stripe.LineItem, ticketType string) ([]types.Item, int64) {
	var ticketItems []types.Item
	var ticketTotal int64
	for _, line := range lineItems {
		kind := stripeLineItemKind(line)
		if line == nil || (kind != "" && kind != "ticket") {
			continue
		}
		ticketTotal += line.AmountTotal
		for i := int64(0); i < line.Quantity; i++ {
			ticketItems = append(ticketItems, types.Item{
				Total: stripePerTicketAmount(line.AmountTotal, line.Quantity, i),
				Desc:  line.Description,
				Type:  ticketType,
			})
		}
	}
	return ticketItems, ticketTotal
}

func stripeLineItemKind(line *stripe.LineItem) string {
	if line != nil && line.Price != nil && line.Price.Product != nil {
		if kind := strings.ToLower(strings.TrimSpace(line.Price.Product.Metadata["line-kind"])); kind != "" {
			return kind
		}
		if strings.HasPrefix(line.Price.Product.Description, "MERCH:") {
			return "merch"
		}
	}
	if line != nil && strings.HasPrefix(line.Description, "MERCH:") {
		return "merch"
	}
	// Older ticket Checkout Sessions predate line-kind metadata. Unknown
	// lines remain tickets for backward compatibility; current merch lines
	// are identified by their expanded Product metadata above.
	return "ticket"
}

func validateVolEmail(r *http.Request, ctx *config.AppContext) (string, string, error) {
	email, err := validatedSessionEmail(r, ctx, true)
	return email, "", err
}

func redirectVolunteerFindShiftLogin(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, "/login?next="+url.QueryEscape("/vols/shift"), http.StatusSeeOther)
}

// validatedSessionEmail returns an email only after validating any
// person-backed session through auth.Resolve. allowPending preserves the
// deliberately narrow post-magic-link state where a verified email has not
// created a person profile yet and therefore has no session version.
func validatedSessionEmail(r *http.Request, ctx *config.AppContext, allowPending bool) (string, error) {
	email := strings.TrimSpace(ctx.Session.GetString(r.Context(), auth.SessionEmailKey))
	personID := strings.TrimSpace(ctx.Session.GetString(r.Context(), auth.SessionPersonIDKey))
	if email == "" && personID == "" {
		return "", fmt.Errorf("missing session credentials")
	}
	// A few isolated handler tests use a session without a database. Production
	// always has a database and therefore always takes the validated path below.
	if ctx.DB == nil {
		if email != "" {
			return email, nil
		}
		return "", fmt.Errorf("missing session credentials")
	}
	if email != "" || personID != "" {
		identity, err := auth.Resolve(r, ctx)
		if err != nil {
			return "", err
		}
		if identity != nil {
			if loginEmail := strings.TrimSpace(identity.LoginEmail); loginEmail != "" {
				return loginEmail, nil
			}
			return strings.TrimSpace(identity.PrimaryEmail), nil
		}
		// Resolve clears revoked and pre-version person sessions. The only
		// session allowed to remain without a resolved person is a pending
		// email-link signup whose verified address has no profile yet.
		email = strings.TrimSpace(ctx.Session.GetString(r.Context(), auth.SessionEmailKey))
		if allowPending && email != "" &&
			ctx.Session.GetString(r.Context(), auth.SessionPersonIDKey) == "" &&
			auth.Method(ctx.Session.GetString(r.Context(), auth.SessionMethodKey)) == auth.MethodEmailLink {
			return email, nil
		}
		return "", fmt.Errorf("missing or revoked session credentials")
	}
	return "", fmt.Errorf("missing or revoked session credentials")
}

func buildShiftDisplays(vol *types.Volunteer, shifts []*types.WorkShift, selectedShifts []*types.WorkShift) map[string][]*ShiftDisplay {
	grouped := make(map[string][]*ShiftDisplay)

	for _, shift := range shifts {
		if shift.ShiftTime == nil {
			continue
		}

		dayKey := shift.DayOf()
		display := &ShiftDisplay{
			Shift:       shift,
			IsAvailable: vol.AvailableOn(shift),
			IsEligible:  shift.Type == nil || !vol.WillNotWork(shift.Type),
			IsFull:      shift.IsFull(),
			IsSelected:  shift.IsAssigned(vol.Ref),
			Conflicts:   shift.Intersects(selectedShifts),
		}

		display.Reason = volunteerShiftSelectionReason(vol, shift, selectedShifts)
		display.CanSelect = display.Reason == ""

		grouped[dayKey] = append(grouped[dayKey], display)
	}

	// Sort each day's shifts by start time
	for _, dayShifts := range grouped {
		sort.Slice(dayShifts, func(i, j int) bool {
			return dayShifts[i].Shift.ShiftTime.Start.Before(dayShifts[j].Shift.ShiftTime.Start)
		})
	}

	return grouped
}

func volunteerShiftSelectionReason(vol *types.Volunteer, shift *types.WorkShift, selectedShifts []*types.WorkShift) string {
	if vol == nil || shift == nil {
		return "Shift is unavailable"
	}
	if shift.IsAssigned(vol.Ref) {
		return "Already selected"
	}
	if len(selectedShifts) >= VolShiftQuota {
		return "Shift target reached"
	}
	if !vol.AvailableOn(shift) {
		return "Not available this day"
	}
	if shift.Type != nil && vol.WillNotWork(shift.Type) {
		return "Job type not preferred"
	}
	if shift.IsFull() {
		return "Shift is full"
	}
	if shift.Intersects(selectedShifts) {
		return "Conflicts with selected shift"
	}
	return ""
}

func getSelectedShifts(vol *types.Volunteer, shifts []*types.WorkShift) []*types.WorkShift {
	var selected []*types.WorkShift
	for _, shift := range shifts {
		if shift.IsAssigned(vol.Ref) {
			selected = append(selected, shift)
		}
	}

	// Sort by day and start time
	sort.Slice(selected, func(i, j int) bool {
		if selected[i].ShiftTime == nil {
			return true
		}
		if selected[j].ShiftTime == nil {
			return false
		}
		return selected[i].ShiftTime.Start.Before(selected[j].ShiftTime.Start)
	})

	return selected
}

func findVolForConf(volapps []*types.Volunteer, confTag string) *types.Volunteer {
	for _, vol := range volapps {
		for _, conf := range vol.ScheduleFor {
			if conf.Tag == confTag {
				return vol
			}
		}
	}
	return nil
}

func VolunteerShiftSignup(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	email, _, err := validateVolEmail(r, ctx)
	if err != nil {
		handle404(w, r, ctx)
		return
	}

	params := mux.Vars(r)
	confTag := params["conf"]

	// Get volunteer applications
	volapps, err := getters.ListVolunteerApps(ctx, email)
	if err != nil {
		http.Error(w, "Unable to load page, please try again later", http.StatusInternalServerError)
		ctx.Err.Printf("/vols/shift/%s listvolunteerapps failed ! %s", confTag, err.Error())
		return
	}

	// Find the volunteer application for this conference
	vol := findVolForConf(volapps, confTag)
	if vol == nil {
		ctx.Err.Printf("/vols/shift/%s no volunteer app for conf", confTag)
		handle404(w, r, ctx)
		return
	}

	// Check if volunteer is in Pending Shifts status
	if vol.Status != "PendingShifts" && vol.Status != "Scheduled" {
		ctx.Err.Printf("/vols/shift/%s volunteer not in Pending Shifts status: %s", confTag, vol.Status)
		handle404(w, r, ctx)
		return
	}

	// Get shifts for this conference
	confShifts, err := getters.GetShiftsForConf(ctx, confTag)
	if err != nil {
		http.Error(w, "Unable to load page, please try again later", http.StatusInternalServerError)
		ctx.Err.Printf("/vols/shift/%s getshiftsforconf failed ! %s", confTag, err.Error())
		return
	}

	// Get currently selected shifts
	selectedShifts := getSelectedShifts(vol, confShifts)

	// Build display data
	shiftDisplays := buildShiftDisplays(vol, confShifts, selectedShifts)

	// Get conference info
	var conf *types.Conf
	for _, c := range vol.ScheduleFor {
		if c.Tag == confTag {
			conf = c
			break
		}
	}

	minShifts := 3
	canSubmit := vol.Status == "PendingShifts" && len(selectedShifts) >= minShifts

	encodedHMAC := r.URL.Query().Get("hr")
	encodedEmail := r.URL.Query().Get("em")

	// Build form helpers (availability + work prefs editor) so the volunteer
	// can update them inline without going back to the application form.
	jobs := listJobs(w, ctx)
	yesJobs := helpers.BuildJobs("yjob-", jobs, false)
	noJobs := helpers.BuildJobs("njob-", jobs, false)

	yesSet := make(map[string]bool)
	for _, j := range vol.WorkYes {
		yesSet[j.Tag] = true
	}
	noSet := make(map[string]bool)
	for _, j := range vol.WorkNo {
		noSet[j.Tag] = true
	}
	for i := range yesJobs {
		yesJobs[i].Checked = yesSet[yesJobs[i].ItemID[len("yjob-"):]]
	}
	for i := range noJobs {
		noJobs[i].Checked = noSet[noJobs[i].ItemID[len("njob-"):]]
	}

	daysList := conf.DaysList("days-", true)
	availSet := make(map[string]bool)
	for _, d := range vol.Availability {
		availSet[d] = true
	}
	for i := range daysList {
		daysList[i].Checked = availSet[daysList[i].ItemID[len("days-"):]]
	}

	err = ctx.TemplateCache.ExecuteTemplate(w, "volunteers/shift_signup.tmpl", &ShiftSignupPage{
		Vol:            vol,
		Conf:           conf,
		AvailShifts:    shiftDisplays,
		SelectedShifts: selectedShifts,
		MinShifts:      minShifts,
		ShiftProgress:  len(selectedShifts),
		CanSubmit:      canSubmit,
		ConfRef:        confTag,
		Email:          encodedEmail,
		HMAC:           encodedHMAC,
		DaysList:       daysList,
		YesJobs:        yesJobs,
		NoJobs:         noJobs,
		Year:           helpers.CurrentYear(),
	})

	if err != nil {
		http.Error(w, "Unable to load page, please try again later", http.StatusInternalServerError)
		ctx.Err.Printf("/vols/shift/%s ExecuteTemplate failed ! %s", confTag, err.Error())
		return
	}
}

func VolunteerSelectShift(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	email, _, err := validateVolEmail(r, ctx)
	if err != nil {
		http.Error(w, "Invalid credentials", http.StatusUnauthorized)
		return
	}

	params := mux.Vars(r)
	confTag := params["conf"]

	limitRequestBody(w, r, maxFormBodyBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	shiftRef := r.Form.Get("shiftRef")

	if shiftRef == "" {
		http.Error(w, "Missing shift reference", http.StatusBadRequest)
		return
	}

	// Get volunteer
	volapps, err := getters.ListVolunteerApps(ctx, email)
	if err != nil {
		http.Error(w, "Unable to load volunteer", http.StatusInternalServerError)
		return
	}

	vol := findVolForConf(volapps, confTag)
	if vol == nil {
		http.Error(w, "Volunteer not found", http.StatusNotFound)
		return
	}
	if vol.Status != "PendingShifts" && vol.Status != "Scheduled" {
		http.Error(w, "Shift selection is not open for this application", http.StatusForbidden)
		return
	}

	confShifts, err := getters.GetShiftsForConf(ctx, confTag)
	if err != nil {
		http.Error(w, "Unable to load shifts", http.StatusInternalServerError)
		return
	}
	selectedShifts := getSelectedShifts(vol, confShifts)
	var targetShift *types.WorkShift
	for _, shift := range confShifts {
		if shift != nil && shift.Ref == shiftRef {
			targetShift = shift
			break
		}
	}
	if targetShift == nil {
		http.Error(w, "Shift not found for this event", http.StatusNotFound)
		return
	}
	if reason := volunteerShiftSelectionReason(vol, targetShift, selectedShifts); reason != "" && reason != "Already selected" {
		http.Error(w, reason, http.StatusConflict)
		return
	}

	// Assign volunteer to shift
	err = getters.AssignVolunteerToShift(ctx, vol.Ref, shiftRef)
	if err != nil {
		ctx.Err.Printf("/vols/shift/%s/select assign failed: %s", confTag, err.Error())
		if errors.Is(err, getters.ErrWorkShiftFull) {
			renderShiftList(w, r, ctx, email, confTag)
			return
		}
		http.Error(w, "Failed to assign shift", http.StatusInternalServerError)
		return
	}

	if err := notifyScheduledShiftAssignment(ctx, vol, targetShift.Conf, targetShift.Ref); err != nil {
		http.Error(w, "Shift assigned, but calendar invitation failed: "+err.Error(), http.StatusInternalServerError)
		return
	}

	// Re-render the shift list
	renderShiftList(w, r, ctx, email, confTag)
}

func VolunteerRemoveShift(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	email, _, err := validateVolEmail(r, ctx)
	if err != nil {
		http.Error(w, "Invalid credentials", http.StatusUnauthorized)
		return
	}

	params := mux.Vars(r)
	confTag := params["conf"]

	limitRequestBody(w, r, maxFormBodyBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	shiftRef := r.Form.Get("shiftRef")

	if shiftRef == "" {
		http.Error(w, "Missing shift reference", http.StatusBadRequest)
		return
	}

	// Get volunteer
	volapps, err := getters.ListVolunteerApps(ctx, email)
	if err != nil {
		http.Error(w, "Unable to load volunteer", http.StatusInternalServerError)
		return
	}

	vol := findVolForConf(volapps, confTag)
	if vol == nil {
		http.Error(w, "Volunteer not found", http.StatusNotFound)
		return
	}

	shifts, err := getters.GetShiftsForConf(ctx, confTag)
	if err != nil {
		http.Error(w, "Unable to load shifts", http.StatusInternalServerError)
		return
	}
	if !volunteerShiftInEvent(shifts, shiftRef) || (vol.Status != "PendingShifts" && vol.Status != "Scheduled") {
		http.Error(w, "Shift removal is not available for this application", http.StatusForbidden)
		return
	}

	// Prevent removal within two weeks of conference start
	if len(vol.ScheduleFor) > 0 && vol.ScheduleFor[0].WithinTwoWeeks() {
		http.Error(w, "Cannot modify shifts within two weeks of the conference", http.StatusBadRequest)
		return
	}

	// Remove volunteer from shift
	err = getters.RemoveVolunteerFromShift(ctx, vol.Ref, shiftRef)
	if err != nil {
		ctx.Err.Printf("/vols/shift/%s/remove failed: %s", confTag, err.Error())
		http.Error(w, "Failed to remove shift", http.StatusInternalServerError)
		return
	}

	// CANCEL ICS for this volunteer's calendar entry.
	// Report calendar delivery failures after saving the removal.
	if err := cancelShiftCalForVol(ctx, vol, shiftRef, confTag); err != nil {
		http.Error(w, "Shift removed, but calendar cancellation failed: "+err.Error(), http.StatusInternalServerError)
		return
	}

	// Re-render the shift list
	renderShiftList(w, r, ctx, email, confTag)
}

// cancelShiftCalForVol looks up the shift + conf and fires a
// CANCEL ICS to the given volunteer, removing the dropped shift
// from their calendar. No-op when the shift has no CalNotif
// (never invited). Lookup and delivery failures are returned to the caller.
func cancelShiftCalForVol(ctx *config.AppContext, vol *types.Volunteer, shiftRef, confTag string) error {
	if vol == nil || vol.Email == "" {
		return nil
	}
	conf, err := getters.GetConfByTag(ctx, confTag)
	if err != nil {
		return err
	}
	if conf == nil {
		return fmt.Errorf("conference not found")
	}
	shifts, err := getters.GetShiftsForConf(ctx, confTag)
	if err != nil {
		return err
	}
	for _, shift := range shifts {
		if shift != nil && shift.Ref == shiftRef {
			return DispatchShiftICSCancelForVol(ctx, shift, conf, vol.Email, vol.Name)
		}
	}
	return fmt.Errorf("shift not found for event")
}

func renderShiftList(w http.ResponseWriter, r *http.Request, ctx *config.AppContext, email, confTag string) {
	// Re-fetch data for updated display
	volapps, err := getters.ListVolunteerApps(ctx, email)
	if err != nil {
		http.Error(w, "Unable to load volunteer", http.StatusInternalServerError)
		return
	}

	vol := findVolForConf(volapps, confTag)
	if vol == nil {
		http.Error(w, "Volunteer not found", http.StatusNotFound)
		return
	}

	confShifts, err := getters.GetShiftsForConf(ctx, confTag)
	if err != nil {
		http.Error(w, "Unable to load shifts", http.StatusInternalServerError)
		return
	}

	selectedShifts := getSelectedShifts(vol, confShifts)
	shiftDisplays := buildShiftDisplays(vol, confShifts, selectedShifts)

	var conf *types.Conf
	for _, c := range vol.ScheduleFor {
		if c.Tag == confTag {
			conf = c
			break
		}
	}

	minShifts := 3
	canSubmit := vol.Status == "PendingShifts" && len(selectedShifts) >= minShifts

	encodedHMAC := r.URL.Query().Get("hr")
	encodedEmail := r.URL.Query().Get("em")

	err = ctx.TemplateCache.ExecuteTemplate(w, "volunteers/shift_list.tmpl", &ShiftSignupPage{
		Vol:            vol,
		Conf:           conf,
		AvailShifts:    shiftDisplays,
		SelectedShifts: selectedShifts,
		MinShifts:      minShifts,
		ShiftProgress:  len(selectedShifts),
		CanSubmit:      canSubmit,
		ConfRef:        confTag,
		Email:          encodedEmail,
		HMAC:           encodedHMAC,
		Year:           helpers.CurrentYear(),
	})

	if err != nil {
		ctx.Err.Printf("shift_list template failed: %s", err.Error())
		http.Error(w, "Template error", http.StatusInternalServerError)
	}
}

func VolunteerSubmitShifts(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	email, _, err := validateVolEmail(r, ctx)
	if err != nil {
		http.Error(w, "Invalid credentials", http.StatusUnauthorized)
		return
	}

	params := mux.Vars(r)
	confTag := params["conf"]

	// Get volunteer
	volapps, err := getters.ListVolunteerApps(ctx, email)
	if err != nil {
		http.Error(w, "Unable to load volunteer", http.StatusInternalServerError)
		return
	}

	vol := findVolForConf(volapps, confTag)
	if vol == nil {
		http.Error(w, "Volunteer not found", http.StatusNotFound)
		return
	}

	if vol.Status != "PendingShifts" {
		http.Error(w, "Only Pending Shifts volunteers can submit shifts", http.StatusConflict)
		return
	}

	// Get shifts and verify minimum
	confShifts, err := getters.GetShiftsForConf(ctx, confTag)
	if err != nil {
		http.Error(w, "Unable to load shifts", http.StatusInternalServerError)
		return
	}

	selectedShifts := getSelectedShifts(vol, confShifts)
	minShifts := 3

	if len(selectedShifts) < minShifts {
		http.Error(w, fmt.Sprintf("Must select at least %d shifts", minShifts), http.StatusBadRequest)
		return
	}

	// Run the full scheduled flow (status update, email, ticket, calendar)
	conf := vol.ScheduleFor[0]
	vol.WorkShifts = selectedShifts
	err = runScheduledFlow(ctx, vol, conf)
	if err != nil {
		ctx.Err.Printf("/vols/shift/%s/submit scheduled flow failed: %s", confTag, err.Error())
		http.Error(w, "Failed to schedule volunteer", http.StatusInternalServerError)
		return
	}

	// Redirect back to the session-authenticated shift dashboard.
	w.Header().Set("HX-Redirect", "/vols/shift")
}

// runScheduledFlow runs the post-status-update logic that promotes a volunteer
// to "Scheduled": updates status, sends onboarding, issues a ticket, subscribes
// to the volunteer newsletter, and sends calendar invites. Caller must populate
// vol.WorkShifts with the assigned shifts. Failures in non-critical steps
// (email, calendar invites) are collected and returned after attempting all steps.
func runScheduledFlow(ctx *config.AppContext, vol *types.Volunteer, conf *types.Conf) error {
	var failures []error
	// Update status
	err := getters.UpdateVolunteerStatus(ctx, vol.Ref, "Scheduled")
	if err != nil {
		return fmt.Errorf("status update: %w", err)
	}

	vol.Status = "Scheduled"
	vol.ScheduleFor = []*types.Conf{conf}

	// Look up VolInfo for orientation details
	volinfo, err := getters.GetVolInfo(ctx, conf.Ref)
	if err != nil {
		ctx.Err.Printf("scheduled flow: failed to get volinfo for %s: %s", conf.Tag, err)
		failures = append(failures, fmt.Errorf("orientation details: %w", err))
	}

	// Send onboarding email
	_, err = emails.OnlyForVolShift(ctx, volinfo, vol)
	if err != nil {
		failures = append(failures, fmt.Errorf("onboarding email: %w", err))
		ctx.Err.Printf("scheduled flow: failed to send onboarding email to %s: %s", vol.Email, err)
	}

	// Issue volunteer ticket
	tixType := "volunteer"
	entry := types.Entry{
		ID:       vol.RegisID(),
		ConfRef:  conf.Ref,
		Currency: "USD",
		Created:  time.Now(),
		Email:    vol.Email,
		Items: []types.Item{
			types.Item{
				Total: 1,
				Desc:  conf.Desc,
				Type:  tixType,
			},
		},
	}

	err = getters.AddTickets(ctx, &entry, "volreg")
	if err != nil {
		return fmt.Errorf("add ticket: %w", err)
	}

	// General newsletter consent is handled when the application is confirmed.
	// Scheduling a shift must not override an opt-out or later unsubscribe.
	err = missives.NewTicketSub(ctx, vol.Email, conf.Tag, tixType, false)
	if err != nil {
		failures = append(failures, fmt.Errorf("newsletter: %w", err))
		ctx.Err.Printf("scheduled flow: newsletter sub failed for %s: %s", vol.Email, err)
	}

	ctx.Infos.Println("Scheduled volunteer, ticket added:", entry.ID)

	// Self-hosted ICS calendar invites: one per shift this
	// volunteer just signed up for, plus one orientation invite if
	// the conf has volinfo.OrientTimes set. No more
	// google.IsLoggedIn() gate — the pipeline runs as long as the
	// mailer is reachable.
	recipient := ics.Attendee{Email: vol.Email, Name: vol.Name}
	for _, shift := range vol.WorkShifts {
		if shift == nil || shift.ShiftTime == nil || shift.ShiftTime.End == nil {
			continue
		}
		if err := dispatchVolunteerShiftInvite(ctx, shift, conf, recipient); err != nil {
			failures = append(failures, fmt.Errorf("shift calendar invite: %w", err))
			ctx.Err.Printf("scheduled flow: cal invite failed for shift %s: %s", shift.Name, err)
		}
	}

	if volinfo != nil && volinfo.OrientTimes != nil && volinfo.OrientTimes.End != nil {
		if err := DispatchOrientICS(ctx, conf, recipient, volinfo.OrientTimes.Start, *volinfo.OrientTimes.End, volinfo.OrientLink); err != nil {
			failures = append(failures, fmt.Errorf("orientation calendar invite: %w", err))
			ctx.Err.Printf("scheduled flow: orientation cal invite failed: %s", err)
		}
	}

	return errors.Join(failures...)
}

func VolAdmin(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	if id := requireConfVolcoord(w, r, ctx); id == nil {
		return
	}

	conf, err := helpers.FindConf(r, ctx)
	if err != nil {
		handle404(w, r, ctx)
		return
	}

	vols, err := getters.ListVolunteersForConf(ctx, conf.Ref)
	if err != nil {
		http.Error(w, "Unable to load volunteers", http.StatusInternalServerError)
		ctx.Err.Printf("/%s/volcoord failed to get volunteers: %s", conf.Tag, err.Error())
		return
	}

	shifts, err := getters.GetShiftsForConf(ctx, conf.Tag)
	if err != nil {
		http.Error(w, "Unable to load shifts", http.StatusInternalServerError)
		ctx.Err.Printf("/%s/volcoord failed to get shifts: %s", conf.Tag, err.Error())
		return
	}

	// Populate WorkShifts for each volunteer
	for _, vol := range vols {
		vol.WorkShifts = getSelectedShifts(vol, shifts)
	}

	// Sort shifts by day and time, earliest first
	sort.SliceStable(shifts, func(i, j int) bool {
		a, b := shifts[i].ShiftTime, shifts[j].ShiftTime
		if a == nil {
			return false
		}
		if b == nil {
			return true
		}
		return a.Start.Before(b.Start)
	})

	// Sort volunteers by created time, most recent first
	sort.SliceStable(vols, func(i, j int) bool {
		a, b := vols[i].CreatedAt, vols[j].CreatedAt
		if a == nil {
			return false
		}
		if b == nil {
			return true
		}
		return a.Before(*b)
	})

	// Compute dashboard stats from the *unfiltered* volunteer list so
	// the headline numbers don't shift when admins click filter chips.
	stats := computeVolAdminStats(vols, shifts)
	allVols := vols

	statusFilter := r.URL.Query().Get("status")

	// Filter by status if requested
	if statusFilter != "" {
		var filtered []*types.Volunteer
		for _, vol := range vols {
			if vol.Status == statusFilter {
				filtered = append(filtered, vol)
			}
		}
		vols = filtered
	}

	missiveList, err := getters.ListOnlyForLetters(ctx)
	if err != nil {
		ctx.Err.Printf("/%s/volcoord failed to load missives: %s", conf.Tag, err.Error())
		// continue without missives
	}

	volinfo, err := getters.GetVolInfo(ctx, conf.Ref)
	if err != nil {
		ctx.Err.Printf("/%s/volcoord failed to load volinfo: %s", conf.Tag, err.Error())
		// continue without volinfo
	}
	orientStartInput, orientEndInput := orientationInputValues(volinfo, conf)
	orientationRecipientCt := len(dedupeAttendees(append(scheduledVolunteerAttendees(allVols), orientationStaffRecipients(ctx, conf.Tag)...)))

	csrf, err := ensureAuthMethodsCSRF(ctx, r)
	if err != nil {
		http.Error(w, "Unable to secure roster form", 500)
		return
	}
	err = ctx.TemplateCache.ExecuteTemplate(w, "volunteers/admin.tmpl", &VolAdminPage{
		RosterCSRF:             csrf,
		Conf:                   conf,
		Volunteers:             vols,
		Shifts:                 shifts,
		VolInfo:                volinfo,
		OrientationStartInput:  orientStartInput,
		OrientationEndInput:    orientEndInput,
		OrientationRecipientCt: orientationRecipientCt,
		StatusFilter:           statusFilter,
		Missives:               missiveList,
		FlashMessage:           r.URL.Query().Get("flash"),
		Year:                   helpers.CurrentYear(),
		DeclineTitle:           defaultVolDeclineTitle(conf),
		DeclineBody:            defaultVolDeclineBody(),
		Stats:                  stats,
		EmailCompose: &EmailComposeData{
			Title:            "Email Selected Volunteers",
			Description:      "Write a one-off email to volunteers. Uses Go template syntax.",
			TitlePlaceholder: "Subject line",
			BodyPlaceholder:  "Hi {{ .Volunteer.Name }},\n\nYour shifts for {{ .Conf.Desc }}...",
			Fields: []EmailFieldGroup{
				fieldGroup(".Volunteer", types.Volunteer{}, false),
				fieldGroup(".Conf", types.Conf{}, false),
				fieldGroup(".VolInfo", types.VolInfo{}, false),
			},
		},
	})
	if err != nil {
		http.Error(w, "Unable to load page", http.StatusInternalServerError)
		ctx.Err.Printf("/%s/volcoord template failed: %s", conf.Tag, err.Error())
	}
}

func VolAdminPromote(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	if id := requireConfVolcoord(w, r, ctx); id == nil {
		return
	}

	conf, err := helpers.FindConf(r, ctx)
	if err != nil {
		handle404(w, r, ctx)
		return
	}

	limitRequestBody(w, r, maxFormBodyBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	targetStatus := r.FormValue("target_status")
	fromStatus := r.FormValue("from_status")

	if targetStatus != "PendingShifts" || fromStatus != "Applied" {
		http.Error(w, "Bulk promotion supports Applied to Pending Shifts only", http.StatusBadRequest)
		return
	}

	vols, err := getters.ListVolunteersForConf(ctx, conf.Ref)
	if err != nil {
		http.Error(w, "Unable to load volunteers", http.StatusInternalServerError)
		return
	}

	promoted, failed := 0, 0
	for _, vol := range vols {
		if vol.Status != fromStatus {
			continue
		}

		if err := changeVolunteerStatus(ctx, vol, conf, nil, targetStatus); err != nil {
			ctx.Err.Printf("/%s/volcoord/promote action failed for %s: %s", conf.Tag, vol.Email, err)
			failed++
			continue
		}

		promoted++
	}

	message := fmt.Sprintf("Promoted and queued signup invitations for %d volunteers; %d actions failed. Failed email sends may leave volunteers Pending Shifts; use Remind Pending Without Shifts to retry.", promoted, failed)
	http.Redirect(w, r, fmt.Sprintf("/%s/volcoord?flash=%s", conf.Tag, url.QueryEscape(message)), http.StatusSeeOther)
}

func VolAdminRemindPendingShifts(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	if id := requireConfVolcoord(w, r, ctx); id == nil {
		return
	}
	conf, err := helpers.FindConf(r, ctx)
	if err != nil {
		handle404(w, r, ctx)
		return
	}
	vols, err := getters.ListVolunteersForConf(ctx, conf.Ref)
	if err != nil {
		ctx.Err.Printf("/%s/volcoord/remind-pending-shifts load volunteers: %s", conf.Tag, err)
		http.Error(w, "Unable to load volunteers", http.StatusInternalServerError)
		return
	}
	shifts, err := getters.GetShiftsForConf(ctx, conf.Tag)
	if err != nil {
		ctx.Err.Printf("/%s/volcoord/remind-pending-shifts load shifts: %s", conf.Tag, err)
		http.Error(w, "Unable to load shifts", http.StatusInternalServerError)
		return
	}

	targeted, sent := 0, 0
	for _, vol := range vols {
		if !volNeedsShiftReminder(vol, shifts) {
			continue
		}
		targeted++
		if _, err := emails.OnlyForVolSignup(ctx, vol, conf); err != nil {
			ctx.Err.Printf("/%s/volcoord/remind-pending-shifts email %s: %s", conf.Tag, vol.Email, err)
			continue
		}
		sent++
	}

	message := "No Pending Shifts volunteers without assignments to remind."
	if targeted > 0 {
		message = fmt.Sprintf("Sent shift signup reminders to %d of %d Pending Shifts volunteers without assignments.", sent, targeted)
	}
	http.Redirect(w, r, fmt.Sprintf("/%s/volcoord?flash=%s", conf.Tag, url.QueryEscape(message)), http.StatusSeeOther)
}

func volNeedsShiftReminder(vol *types.Volunteer, shifts []*types.WorkShift) bool {
	return vol != nil && vol.Status == "PendingShifts" && len(getSelectedShifts(vol, shifts)) == 0
}

func VolAdminAutoAssign(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	if id := requireConfVolcoord(w, r, ctx); id == nil {
		return
	}

	conf, err := helpers.FindConf(r, ctx)
	if err != nil {
		handle404(w, r, ctx)
		return
	}

	vols, err := getters.ListVolunteersForConf(ctx, conf.Ref)
	if err != nil {
		http.Error(w, "Unable to load volunteers", http.StatusInternalServerError)
		ctx.Err.Printf("/%s/volcoord/auto-assign failed to get volunteers: %s", conf.Tag, err.Error())
		return
	}

	shifts, err := getters.GetShiftsForConf(ctx, conf.Tag)
	if err != nil {
		http.Error(w, "Unable to load shifts", http.StatusInternalServerError)
		ctx.Err.Printf("/%s/volcoord/auto-assign failed to get shifts: %s", conf.Tag, err.Error())
		return
	}

	// Only consider PendingShifts volunteers; pre-populate their existing assignments
	var eligibleVols []*types.Volunteer
	for _, vol := range vols {
		if vol.Status != "PendingShifts" {
			continue
		}
		vol.WorkShifts = getSelectedShifts(vol, shifts)
		eligibleVols = append(eligibleVols, vol)
	}

	err = volunteers.AssignShifts(ctx, eligibleVols, shifts)
	if err != nil {
		ctx.Err.Printf("/%s/volcoord/auto-assign failed: %s", conf.Tag, err.Error())
		http.Error(w, "Shift assignment did not fully complete; reload to review assigned shifts", http.StatusInternalServerError)
		return
	}

	http.Redirect(w, r, fmt.Sprintf("/%s/volcoord", conf.Tag), http.StatusSeeOther)
}

func VolunteerDecline(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	email, _, err := validateVolEmail(r, ctx)
	if err != nil {
		http.Error(w, "Invalid credentials", http.StatusUnauthorized)
		return
	}

	params := mux.Vars(r)
	confTag := params["conf"]

	volapps, err := getters.ListVolunteerApps(ctx, email)
	if err != nil {
		http.Error(w, "Unable to load volunteer", http.StatusInternalServerError)
		return
	}

	vol := findVolForConf(volapps, confTag)
	if vol == nil {
		http.Error(w, "Volunteer not found", http.StatusNotFound)
		return
	}

	if vol.Status == "Declined" {
		http.Error(w, "Already declined", http.StatusBadRequest)
		return
	}

	if len(vol.ScheduleFor) == 0 {
		http.Error(w, "No conference associated", http.StatusBadRequest)
		return
	}
	conf := vol.ScheduleFor[0]

	// Prevent cancellation within two weeks of conference start
	if vol.Status == "Scheduled" && conf.WithinTwoWeeks() {
		http.Error(w, "Cannot cancel shifts within two weeks of the conference. Please reach out to the organizers if you can no longer attend.", http.StatusBadRequest)
		return
	}

	confShifts, err := getters.GetShiftsForConf(ctx, confTag)
	if err != nil {
		http.Error(w, "Unable to load shifts; cancellation was not completed", http.StatusInternalServerError)
		return
	}
	if err := changeVolunteerStatus(ctx, vol, conf, confShifts, "Declined"); err != nil {
		ctx.Err.Printf("volunteer decline: %s", err)
		http.Error(w, "Cancellation did not fully complete: "+err.Error(), http.StatusInternalServerError)
		return
	}

	// Redirect back to the session-authenticated shift dashboard.
	http.Redirect(w, r, "/vols/shift", http.StatusSeeOther)
}

// volAdminLoadVol fetches a single volunteer for the conf, populates their
// volSelfRedirect returns the volunteer to their session-authenticated shift page.
func volSelfRedirect(w http.ResponseWriter, r *http.Request, confTag string) {
	http.Redirect(w, r, "/vols/shift/"+url.PathEscape(confTag), http.StatusSeeOther)
}

func VolunteerUpdateAvailability(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	email, _, err := validateVolEmail(r, ctx)
	if err != nil {
		http.Error(w, "Invalid credentials", http.StatusUnauthorized)
		return
	}

	params := mux.Vars(r)
	confTag := params["conf"]

	volapps, err := getters.ListVolunteerApps(ctx, email)
	if err != nil {
		http.Error(w, "Unable to load volunteer", http.StatusInternalServerError)
		return
	}
	vol := findVolForConf(volapps, confTag)
	if vol == nil {
		http.Error(w, "Volunteer not found", http.StatusNotFound)
		return
	}

	limitRequestBody(w, r, maxFormBodyBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	var days []string
	for k := range r.PostForm {
		if strings.HasPrefix(k, "days-") {
			days = append(days, k[len("days-"):])
		}
	}

	err = getters.UpdateVolunteerAvailability(ctx, vol.Ref, days)
	if err != nil {
		ctx.Err.Printf("/vols/shift/%s/availability update failed: %s", confTag, err)
		http.Error(w, "Failed to update availability", http.StatusInternalServerError)
		return
	}

	volSelfRedirect(w, r, confTag)
}

func VolunteerUpdateWorkPrefs(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	email, _, err := validateVolEmail(r, ctx)
	if err != nil {
		http.Error(w, "Invalid credentials", http.StatusUnauthorized)
		return
	}

	params := mux.Vars(r)
	confTag := params["conf"]

	volapps, err := getters.ListVolunteerApps(ctx, email)
	if err != nil {
		http.Error(w, "Unable to load volunteer", http.StatusInternalServerError)
		return
	}
	vol := findVolForConf(volapps, confTag)
	if vol == nil {
		http.Error(w, "Volunteer not found", http.StatusNotFound)
		return
	}

	jobs := listJobs(w, ctx)
	limitRequestBody(w, r, maxFormBodyBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	yesJobs := helpers.ParseFormJobs("yjob-", r.PostForm, jobs)
	noJobs := helpers.ParseFormJobs("njob-", r.PostForm, jobs)

	yesRefs := make([]string, len(yesJobs))
	for i, j := range yesJobs {
		yesRefs[i] = j.Ref
	}
	noRefs := make([]string, len(noJobs))
	for i, j := range noJobs {
		noRefs[i] = j.Ref
	}

	err = getters.UpdateVolunteerWorkPrefs(ctx, vol.Ref, yesRefs, noRefs)
	if err != nil {
		ctx.Err.Printf("/vols/shift/%s/work-prefs update failed: %s", confTag, err)
		http.Error(w, "Failed to update work preferences", http.StatusInternalServerError)
		return
	}

	volSelfRedirect(w, r, confTag)
}

// WorkShifts from the current shift assignments, and returns it. Used by
// every per-volunteer admin handler. Returns nil and writes an error response
// on failure.
func volAdminLoadVol(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) (*types.Conf, *types.Volunteer, []*types.WorkShift) {
	conf, err := helpers.FindConf(r, ctx)
	if err != nil {
		handle404(w, r, ctx)
		return nil, nil, nil
	}

	params := mux.Vars(r)
	volRef := params["volRef"]

	// Use a direct page fetch (strongly consistent) so the page reflects any
	// edits made in a preceding write within the same redirect chain. The
	// QueryDatabase index used by ListVolunteersForConf is eventually
	// consistent and can return stale results immediately after a PATCH.
	vol, err := getters.FetchVolunteer(ctx, volRef)
	if err != nil {
		http.Error(w, "Unable to load volunteer", http.StatusInternalServerError)
		ctx.Err.Printf("vol admin: failed to fetch vol %s: %s", volRef, err.Error())
		return nil, nil, nil
	}
	if vol == nil {
		handle404(w, r, ctx)
		return nil, nil, nil
	}

	if !volunteerBelongsToConf(vol, conf) {
		handle404(w, r, ctx)
		return nil, nil, nil
	}

	shifts, err := getters.GetShiftsForConf(ctx, conf.Tag)
	if err != nil {
		http.Error(w, "Unable to load shifts", http.StatusInternalServerError)
		ctx.Err.Printf("vol admin: failed to load shifts for %s: %s", conf.Tag, err.Error())
		return nil, nil, nil
	}
	vol.WorkShifts = getSelectedShifts(vol, shifts)

	return conf, vol, shifts
}

func VolAdminDetails(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	if id := requireConfVolcoord(w, r, ctx); id == nil {
		return
	}

	conf, vol, shifts := volAdminLoadVol(w, r, ctx)
	if vol == nil {
		return
	}

	// Build form helpers, marking current values as Checked
	jobs := listJobs(w, ctx)
	yesJobs := helpers.BuildJobs("yjob-", jobs, false)
	noJobs := helpers.BuildJobs("njob-", jobs, false)

	// Mark which jobs are currently in WorkYes/WorkNo
	yesSet := make(map[string]bool)
	for _, j := range vol.WorkYes {
		yesSet[j.Tag] = true
	}
	noSet := make(map[string]bool)
	for _, j := range vol.WorkNo {
		noSet[j.Tag] = true
	}
	for i := range yesJobs {
		yesJobs[i].Checked = yesSet[yesJobs[i].ItemID[len("yjob-"):]]
	}
	for i := range noJobs {
		noJobs[i].Checked = noSet[noJobs[i].ItemID[len("njob-"):]]
	}

	daysList := conf.DaysList("days-", true)
	availSet := make(map[string]bool)
	for _, d := range vol.Availability {
		availSet[d] = true
	}
	for i := range daysList {
		daysList[i].Checked = availSet[daysList[i].ItemID[len("days-"):]]
	}

	// Build shift selection display data (mirrors the volunteer's own selection page)
	selectedShifts := getSelectedShifts(vol, shifts)
	shiftDisplays := buildShiftDisplays(vol, shifts, selectedShifts)

	// Sorted day keys so the table renders chronologically
	dayKeys := make([]string, 0, len(shiftDisplays))
	for k := range shiftDisplays {
		dayKeys = append(dayKeys, k)
	}
	sort.Slice(dayKeys, func(i, j int) bool {
		return shiftDisplays[dayKeys[i]][0].Shift.ShiftTime.Start.Before(
			shiftDisplays[dayKeys[j]][0].Shift.ShiftTime.Start)
	})

	// Unique job types appearing in this conf's shifts (for the type filter)
	seenJobs := make(map[string]bool)
	var jobTypes []*types.JobType
	for _, s := range shifts {
		if s.Type == nil || seenJobs[s.Type.Tag] {
			continue
		}
		seenJobs[s.Type.Tag] = true
		jobTypes = append(jobTypes, s.Type)
	}
	sort.Slice(jobTypes, func(i, j int) bool {
		return jobTypes[i].Title < jobTypes[j].Title
	})

	err := ctx.TemplateCache.ExecuteTemplate(w, "volunteers/vol_details.tmpl", &VolDetailsPage{
		Conf:           conf,
		Vol:            vol,
		AllShifts:      shifts,
		ShiftDisplays:  shiftDisplays,
		SelectedShifts: selectedShifts,
		DayKeys:        dayKeys,
		JobTypes:       jobTypes,
		YesJobs:        yesJobs,
		NoJobs:         noJobs,
		DaysList:       daysList,
		Statuses:       []string{"Applied", "Waitlist", "PendingShifts", "Scheduled", "Declined"},
		Year:           helpers.CurrentYear(),
	})
	if err != nil {
		http.Error(w, "Unable to load page", http.StatusInternalServerError)
		ctx.Err.Printf("vol admin details template failed: %s", err.Error())
	}
}

// computeVolAdminStats sums shift capacity vs assignments and counts
// volunteers still in pre-scheduled states. VolsNeeded is ceil-divided
// by VolShiftQuota so a 15-spot gap with a 3-shift quota reads as 5
// vols needed (matching the user-facing wording).
func computeVolAdminStats(vols []*types.Volunteer, shifts []*types.WorkShift) *VolAdminStats {
	s := &VolAdminStats{}
	for _, sh := range shifts {
		if sh == nil {
			continue
		}
		s.ShiftsTotal += int(sh.MaxVols)
		assigned := len(sh.AssigneesRef)
		if assigned > int(sh.MaxVols) {
			assigned = int(sh.MaxVols)
		}
		s.ShiftsFilled += assigned
	}
	s.ShiftsLeft = s.ShiftsTotal - s.ShiftsFilled
	if s.ShiftsLeft < 0 {
		s.ShiftsLeft = 0
	}
	for _, v := range vols {
		if v == nil {
			continue
		}
		if v.Status == "Applied" || v.Status == "PendingShifts" {
			s.UnscheduledVols++
		}
		if v.Status == "PendingShifts" && len(v.WorkShifts) == 0 {
			s.PendingNoShifts++
		}
	}
	if s.ShiftsLeft > 0 && VolShiftQuota > 0 {
		s.VolsNeeded = (s.ShiftsLeft + VolShiftQuota - 1) / VolShiftQuota
	}
	return s
}

func volAdminRedirect(w http.ResponseWriter, r *http.Request, conf *types.Conf, volRef string) {
	// Honor an optional `return` form value so callers (e.g. the admin
	// list page's quick-action buttons) can stay on their current view
	// instead of bouncing into the vol_details page. Only accept paths
	// rooted at /vols/admin/<this-conf>/ to avoid open-redirect.
	if ret := r.FormValue("return"); ret != "" {
		prefix := fmt.Sprintf("/%s/volcoord", conf.Tag)
		if strings.HasPrefix(ret, prefix+"/") || ret == prefix || strings.HasPrefix(ret, prefix+"?") {
			http.Redirect(w, r, ret, http.StatusSeeOther)
			return
		}
	}
	http.Redirect(w, r, fmt.Sprintf("/%s/volcoord/vol/%s", conf.Tag, volRef), http.StatusSeeOther)
}

func VolAdminUpdateStatus(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	if id := requireConfVolcoord(w, r, ctx); id == nil {
		return
	}

	conf, vol, shifts := volAdminLoadVol(w, r, ctx)
	if vol == nil {
		return
	}

	limitRequestBody(w, r, maxFormBodyBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	status := r.FormValue("status")
	if status == "" {
		http.Error(w, "Missing status", http.StatusBadRequest)
		return
	}

	if err := changeVolunteerStatus(ctx, vol, conf, shifts, status); err != nil {
		ctx.Err.Printf("vol admin status action: %s", err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	volAdminRedirect(w, r, conf, vol.Ref)
}

func VolAdminUpdateAvailability(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	if id := requireConfVolcoord(w, r, ctx); id == nil {
		return
	}

	conf, vol, _ := volAdminLoadVol(w, r, ctx)
	if vol == nil {
		return
	}

	limitRequestBody(w, r, maxFormBodyBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	var days []string
	for k := range r.PostForm {
		if strings.HasPrefix(k, "days-") {
			days = append(days, k[len("days-"):])
		}
	}

	err := getters.UpdateVolunteerAvailability(ctx, vol.Ref, days)
	if err != nil {
		ctx.Err.Printf("vol admin update availability failed: %s", err)
		http.Error(w, "Failed to update availability", http.StatusInternalServerError)
		return
	}

	volAdminRedirect(w, r, conf, vol.Ref)
}

func VolAdminUpdateWorkPrefs(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	if id := requireConfVolcoord(w, r, ctx); id == nil {
		return
	}

	conf, vol, _ := volAdminLoadVol(w, r, ctx)
	if vol == nil {
		return
	}

	jobs := listJobs(w, ctx)
	limitRequestBody(w, r, maxFormBodyBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	yesJobs := helpers.ParseFormJobs("yjob-", r.PostForm, jobs)
	noJobs := helpers.ParseFormJobs("njob-", r.PostForm, jobs)

	yesRefs := make([]string, len(yesJobs))
	for i, j := range yesJobs {
		yesRefs[i] = j.Ref
	}
	noRefs := make([]string, len(noJobs))
	for i, j := range noJobs {
		noRefs[i] = j.Ref
	}

	err := getters.UpdateVolunteerWorkPrefs(ctx, vol.Ref, yesRefs, noRefs)
	if err != nil {
		ctx.Err.Printf("vol admin update work prefs failed: %s", err)
		http.Error(w, "Failed to update work preferences", http.StatusInternalServerError)
		return
	}

	volAdminRedirect(w, r, conf, vol.Ref)
}

func VolAdminAddShift(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	if id := requireConfVolcoord(w, r, ctx); id == nil {
		return
	}

	conf, vol, shifts := volAdminLoadVol(w, r, ctx)
	if vol == nil {
		return
	}

	limitRequestBody(w, r, maxFormBodyBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	shiftRef := r.FormValue("shiftRef")
	if shiftRef == "" {
		http.Error(w, "Missing shiftRef", http.StatusBadRequest)
		return
	}

	if !volunteerShiftInEvent(shifts, shiftRef) || vol.Status == "Declined" {
		http.Error(w, "Shift or volunteer is not eligible for this event", http.StatusBadRequest)
		return
	}

	err := getters.AssignVolunteerToShift(ctx, vol.Ref, shiftRef)
	if err != nil {
		ctx.Err.Printf("vol admin add shift failed: %s", err)
		http.Error(w, "Failed to add shift", http.StatusInternalServerError)
		return
	}

	if err := notifyScheduledShiftAssignment(ctx, vol, conf, shiftRef); err != nil {
		http.Error(w, "Shift assigned, but calendar invitation failed: "+err.Error(), http.StatusInternalServerError)
		return
	}

	volAdminRedirect(w, r, conf, vol.Ref)
}

func VolAdminRemoveShift(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	if id := requireConfVolcoord(w, r, ctx); id == nil {
		return
	}

	conf, vol, shifts := volAdminLoadVol(w, r, ctx)
	if vol == nil {
		return
	}

	limitRequestBody(w, r, maxFormBodyBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	shiftRef := r.FormValue("shiftRef")
	if shiftRef == "" {
		http.Error(w, "Missing shiftRef", http.StatusBadRequest)
		return
	}

	if !volunteerShiftInEvent(shifts, shiftRef) || vol.Status == "Declined" {
		http.Error(w, "Shift or volunteer is not eligible for this event", http.StatusBadRequest)
		return
	}

	err := getters.RemoveVolunteerFromShift(ctx, vol.Ref, shiftRef)
	if err != nil {
		ctx.Err.Printf("vol admin remove shift failed: %s", err)
		http.Error(w, "Failed to remove shift", http.StatusInternalServerError)
		return
	}

	// CANCEL ICS for this volunteer's calendar entry — vol
	// admin removed them from the shift, so it shouldn't sit
	// on their calendar.
	if err := cancelShiftCalForVol(ctx, vol, shiftRef, conf.Tag); err != nil {
		http.Error(w, "Shift removed, but calendar cancellation failed: "+err.Error(), http.StatusInternalServerError)
		return
	}

	volAdminRedirect(w, r, conf, vol.Ref)
}

func VolAdminMarkScheduled(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	if id := requireConfVolcoord(w, r, ctx); id == nil {
		return
	}

	conf, vol, _ := volAdminLoadVol(w, r, ctx)
	if vol == nil {
		return
	}

	if vol.Status != "PendingShifts" && vol.Status != "Scheduled" {
		http.Error(w, "Move the volunteer to Pending Shifts before scheduling", http.StatusConflict)
		return
	}
	if len(vol.WorkShifts) == 0 {
		http.Error(w, "Cannot schedule a volunteer with zero assigned shifts", http.StatusBadRequest)
		return
	}
	if err := runScheduledFlow(ctx, vol, conf); err != nil {
		ctx.Err.Printf("vol admin mark scheduled failed for %s: %s", vol.Ref, err)
		http.Error(w, "Scheduling did not fully complete: "+err.Error(), http.StatusInternalServerError)
		return
	}

	volAdminRedirect(w, r, conf, vol.Ref)
}

func VolAdminBulkEmail(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	if id := requireConfVolcoord(w, r, ctx); id == nil {
		return
	}

	conf, err := helpers.FindConf(r, ctx)
	if err != nil {
		handle404(w, r, ctx)
		return
	}

	limitRequestBody(w, r, maxFormBodyBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	volRefs := r.Form["vol_refs"]

	testEmail := r.FormValue("test_email")
	isTest := r.FormValue("send_test") == "1" && testEmail != ""

	if len(volRefs) == 0 && !isTest {
		http.Redirect(w, r, fmt.Sprintf("/%s/volcoord?flash=No+volunteers+selected", conf.Tag), http.StatusSeeOther)
		return
	}

	// Load volunteers + filter to selected
	allVols, err := getters.ListVolunteersForConf(ctx, conf.Ref)
	if err != nil {
		http.Error(w, "Unable to load volunteers", http.StatusInternalServerError)
		return
	}

	refSet := make(map[string]bool, len(volRefs))
	for _, ref := range volRefs {
		refSet[ref] = true
	}

	var targets []*types.Volunteer
	for _, v := range allVols {
		if refSet[v.Ref] {
			targets = append(targets, v)
		}
	}

	// Pre-load shifts and volinfo so each send can include shift context
	shifts, err := getters.GetShiftsForConf(ctx, conf.Tag)
	if err != nil {
		ctx.Err.Printf("/%s/volcoord/email failed to load shifts: %s", conf.Tag, err.Error())
	}
	for _, v := range targets {
		v.WorkShifts = getSelectedShifts(v, shifts)
	}

	volinfo, err := getters.GetVolInfo(ctx, conf.Ref)
	if err != nil {
		ctx.Err.Printf("/%s/volcoord/email failed to load volinfo: %s", conf.Tag, err.Error())
	}

	sent := 0
	title := r.FormValue("title")
	body := r.FormValue("body")
	if title == "" || body == "" {
		http.Redirect(w, r, fmt.Sprintf("/%s/volcoord?flash=Title+and+body+required", conf.Tag), http.StatusSeeOther)
		return
	}

	if isTest {
		// Use first selected volunteer, or first available if none selected
		var testVol *types.Volunteer
		if len(targets) > 0 {
			testVol = targets[0]
		} else if len(allVols) > 0 {
			testVol = allVols[0]
		}
		if testVol == nil {
			http.Redirect(w, r, fmt.Sprintf("/%s/volcoord?flash=No+volunteers+available+for+test", conf.Tag), http.StatusSeeOther)
			return
		}
		tv := *testVol
		tv.Email = testEmail
		_, err := emails.SendCustomToVol(ctx, &tv, conf, volinfo, title, body)
		if err != nil {
			ctx.Err.Printf("/%s/volcoord/email test -> %s failed: %s", conf.Tag, testEmail, err)
			http.Redirect(w, r, fmt.Sprintf("/%s/volcoord?flash=Test+email+failed", conf.Tag), http.StatusSeeOther)
			return
		}
		http.Redirect(w, r, fmt.Sprintf("/%s/volcoord?flash=Test+sent+to+%s", conf.Tag, testEmail), http.StatusSeeOther)
		return
	}

	for _, v := range targets {
		_, err := emails.SendCustomToVol(ctx, v, conf, volinfo, title, body)
		if err != nil {
			ctx.Err.Printf("/%s/volcoord/email custom -> %s failed: %s", conf.Tag, v.Email, err)
			continue
		}
		sent++
	}

	flash := fmt.Sprintf("Sent+to+%d+of+%d+volunteers", sent, len(targets))
	http.Redirect(w, r, fmt.Sprintf("/%s/volcoord?flash=%s", conf.Tag, flash), http.StatusSeeOther)
}

func defaultVolDeclineTitle(conf *types.Conf) string {
	return fmt.Sprintf("Volunteer update for %s", conf.Desc)
}

func defaultVolDeclineBody() string {
	return "Hi {{ .Volunteer.Name }},\n\nThank you again for applying to volunteer at {{ .Conf.Desc }}. We had more volunteer interest than available shifts this time, so we are not able to add you to the volunteer roster for this event.\n\nWe would still love to have you join us as an attendee. You can use discount code `{{ .DiscountCode.CodeName }}` for a discounted ticket.\n\nThank you for being willing to help make bitcoin++ happen.\n\n- bitcoin++"
}

func VolAdminDeclineSelected(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	if id := requireConfVolcoord(w, r, ctx); id == nil {
		return
	}

	conf, err := helpers.FindConf(r, ctx)
	if err != nil {
		handle404(w, r, ctx)
		return
	}

	limitRequestBody(w, r, maxFormBodyBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	volRefs := r.Form["vol_refs"]
	testEmail := strings.TrimSpace(r.FormValue("decline_test_email"))
	isTest := r.FormValue("decline_send_test") == "1"
	if isTest && testEmail == "" {
		http.Redirect(w, r, fmt.Sprintf("/%s/volcoord?flash=%s", conf.Tag, url.QueryEscape("Test email is required")), http.StatusSeeOther)
		return
	}
	if len(volRefs) == 0 && !isTest {
		http.Redirect(w, r, fmt.Sprintf("/%s/volcoord?flash=%s", conf.Tag, url.QueryEscape("No volunteers selected")), http.StatusSeeOther)
		return
	}

	title := strings.TrimSpace(r.FormValue("decline_title"))
	body := strings.TrimSpace(r.FormValue("decline_body"))
	if title == "" || body == "" {
		http.Redirect(w, r, fmt.Sprintf("/%s/volcoord?flash=%s", conf.Tag, url.QueryEscape("Decline title and body are required")), http.StatusSeeOther)
		return
	}

	discount, err := validateVolDeclineDiscount(ctx, conf, r.FormValue("decline_discount_code"))
	if err != nil {
		http.Redirect(w, r, fmt.Sprintf("/%s/volcoord?flash=%s", conf.Tag, url.QueryEscape(err.Error())), http.StatusSeeOther)
		return
	}

	allVols, err := getters.ListVolunteersForConf(ctx, conf.Ref)
	if err != nil {
		http.Error(w, "Unable to load volunteers", http.StatusInternalServerError)
		return
	}

	shifts, err := getters.GetShiftsForConf(ctx, conf.Tag)
	if err != nil {
		ctx.Err.Printf("/%s/volcoord/decline-selected failed to load shifts: %s", conf.Tag, err.Error())
	}

	refSet := make(map[string]bool, len(volRefs))
	for _, ref := range volRefs {
		refSet[ref] = true
	}

	var targets []*types.Volunteer
	var firstEligible *types.Volunteer
	for _, v := range allVols {
		if !volBulkDeclineStatusAllowed(v.Status) {
			continue
		}
		v.WorkShifts = getSelectedShifts(v, shifts)
		if firstEligible == nil {
			firstEligible = v
		}
		if refSet[v.Ref] {
			targets = append(targets, v)
		}
	}

	volinfo, err := getters.GetVolInfo(ctx, conf.Ref)
	if err != nil {
		ctx.Err.Printf("/%s/volcoord/decline-selected failed to load volinfo: %s", conf.Tag, err.Error())
	}

	if isTest {
		testVol := firstEligible
		if len(targets) > 0 {
			testVol = targets[0]
		}
		if testVol == nil {
			http.Redirect(w, r, fmt.Sprintf("/%s/volcoord?flash=%s", conf.Tag, url.QueryEscape("No Applied or Pending Shifts volunteers available for test")), http.StatusSeeOther)
			return
		}
		tv := *testVol
		tv.Email = testEmail
		if _, err := emails.SendCustomToVolWithDiscount(ctx, &tv, conf, volinfo, discount, title, body); err != nil {
			ctx.Err.Printf("/%s/volcoord/decline-selected test -> %s failed: %s", conf.Tag, testEmail, err)
			http.Redirect(w, r, fmt.Sprintf("/%s/volcoord?flash=%s", conf.Tag, url.QueryEscape("Test decline email failed")), http.StatusSeeOther)
			return
		}
		http.Redirect(w, r, fmt.Sprintf("/%s/volcoord?flash=%s", conf.Tag, url.QueryEscape("Test decline email sent to "+testEmail)), http.StatusSeeOther)
		return
	}

	sent := 0
	declined := 0
	for _, v := range targets {
		if _, err := emails.SendCustomToVolWithDiscount(ctx, v, conf, volinfo, discount, title, body); err != nil {
			ctx.Err.Printf("/%s/volcoord/decline-selected custom -> %s failed: %s", conf.Tag, v.Email, err)
			continue
		}
		sent++

		if err := releaseVolunteerShifts(ctx, conf, v, shifts, "volcoord/decline-selected"); err != nil {
			ctx.Err.Printf("decline cleanup: %s", err)
			continue
		}
		if err := getters.UpdateVolunteerStatus(ctx, v.Ref, "Declined"); err != nil {
			ctx.Err.Printf("/%s/volcoord/decline-selected status %s failed: %s", conf.Tag, v.Email, err)
			continue
		}
		declined++
	}

	flash := fmt.Sprintf("Sent decline email to %d of %d selected volunteers. Moved %d to Declined.", sent, len(targets), declined)
	http.Redirect(w, r, fmt.Sprintf("/%s/volcoord?flash=%s", conf.Tag, url.QueryEscape(flash)), http.StatusSeeOther)
}

func volBulkDeclineStatusAllowed(status string) bool {
	return status == "Applied" || status == "PendingShifts"
}

func validateVolDeclineDiscount(ctx *config.AppContext, conf *types.Conf, code string) (*types.DiscountCode, error) {
	code = strings.TrimSpace(code)
	if code == "" {
		return nil, fmt.Errorf("Discount code is required")
	}
	discount, err := getters.FindDiscount(ctx, code)
	if err != nil {
		return nil, fmt.Errorf("Discount lookup failed: %w", err)
	}
	if discount == nil {
		return nil, fmt.Errorf("Discount code %q was not found", code)
	}
	if len(discount.ConfRef) > 0 {
		found := false
		for _, ref := range discount.ConfRef {
			if ref == conf.Ref {
				found = true
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("Discount code %q is not valid for %s", discount.CodeName, conf.Desc)
		}
	}
	if discount.MaxUses > 0 && discount.UsesCount >= discount.MaxUses {
		return nil, fmt.Errorf("Discount code %q has been fully redeemed", discount.CodeName)
	}
	if discount.IsDateExpired(time.Now().UTC()) {
		return nil, fmt.Errorf("Discount code %q is not active today", discount.CodeName)
	}
	return discount, nil
}

func releaseVolunteerShifts(ctx *config.AppContext, conf *types.Conf, vol *types.Volunteer, shifts []*types.WorkShift, label string) error {
	var failures []error
	selectedShifts := vol.WorkShifts
	if selectedShifts == nil {
		selectedShifts = getSelectedShifts(vol, shifts)
	}
	for _, shift := range selectedShifts {
		if shift == nil {
			continue
		}
		if err := getters.RemoveVolunteerFromShift(ctx, vol.Ref, shift.Ref); err != nil {
			failures = append(failures, err)
			ctx.Err.Printf("/%s/%s remove shift %s for %s failed: %s", conf.Tag, label, shift.Name, vol.Email, err)
			continue
		}
		if dErr := DispatchShiftICSCancelForVol(ctx, shift, conf, vol.Email, vol.Name); dErr != nil {
			failures = append(failures, dErr)
			ctx.Err.Printf("/%s/%s cancel-cal %q for %s: %s", conf.Tag, label, shift.Name, vol.Email, dErr)
		}
	}
	return errors.Join(failures...)
}

// parseShiftFormTimes turns a date (YYYY-MM-DD or 01/02/2006) plus two HH:MM
// time strings into start/end time.Time values in the conference's timezone.
// End is rolled over to the next day if it's earlier than start (e.g. an
// overnight shift).
func parseShiftFormTimes(conf *types.Conf, dayStr, startStr, endStr string) (time.Time, time.Time, error) {
	// Accept either Notion's "01/02/2006" or HTML date input "2006-01-02"
	loc := conf.Loc()
	var day time.Time
	var err error
	if t, e := time.ParseInLocation("2006-01-02", dayStr, loc); e == nil {
		day = t
	} else if t, e := time.ParseInLocation("01/02/2006", dayStr, loc); e == nil {
		day = t
	} else {
		return time.Time{}, time.Time{}, fmt.Errorf("invalid date %q", dayStr)
	}

	startHM, err := time.Parse("15:04", startStr)
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("invalid start time %q", startStr)
	}
	endHM, err := time.Parse("15:04", endStr)
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("invalid end time %q", endStr)
	}

	start := time.Date(day.Year(), day.Month(), day.Day(), startHM.Hour(), startHM.Minute(), 0, 0, loc)
	end := time.Date(day.Year(), day.Month(), day.Day(), endHM.Hour(), endHM.Minute(), 0, 0, loc)
	if !end.After(start) {
		end = end.Add(24 * time.Hour)
	}
	return start, end, nil
}

// findJobByTag locates a JobType by its Tag from a loaded job list.
func findJobByTag(jobs []*types.JobType, tag string) *types.JobType {
	for _, j := range jobs {
		if j.Tag == tag {
			return j
		}
	}
	return nil
}

func VolAdminShifts(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	if id := requireConfVolcoord(w, r, ctx); id == nil {
		return
	}

	conf, err := helpers.FindConf(r, ctx)
	if err != nil {
		handle404(w, r, ctx)
		return
	}

	shifts, err := getters.GetShiftsForConf(ctx, conf.Tag)
	if err != nil {
		http.Error(w, "Unable to load shifts", http.StatusInternalServerError)
		ctx.Err.Printf("/%s/volcoord/shifts failed to get shifts: %s", conf.Tag, err.Error())
		return
	}

	jobs, err := getters.ListJobTypes(ctx)
	if err != nil {
		ctx.Err.Printf("/%s/volcoord/shifts failed to fetch jobs: %s", conf.Tag, err.Error())
	}

	// Resolve all unique assignees → Volunteer for name display
	volMap := make(map[string]*types.Volunteer)
	allVols, err := getters.ListVolunteersForConf(ctx, conf.Ref)
	if err != nil {
		ctx.Err.Printf("/%s/volcoord/shifts failed to load vols: %s", conf.Tag, err.Error())
	}
	for _, v := range allVols {
		v.WorkShifts = getSelectedShifts(v, shifts)
		volMap[v.Ref] = v
	}
	sort.Slice(allVols, func(i, j int) bool {
		return strings.ToLower(allVols[i].Name) < strings.ToLower(allVols[j].Name)
	})
	candidates := make(map[string][]*types.Volunteer, len(shifts))
	for _, shift := range shifts {
		assigned := make(map[string]bool, len(shift.AssigneesRef))
		for _, ref := range shift.AssigneesRef {
			assigned[ref] = true
		}
		for _, vol := range allVols {
			if !assigned[vol.Ref] && vol.Status != "Declined" {
				candidates[shift.Ref] = append(candidates[shift.Ref], vol)
			}
		}
	}

	// Per-day ConfInfo strip — used below to widen the gantt's
	// MinHour/MaxHour bounds with doors-open / doors-close so a
	// coord can drag a shift earlier than the existing earliest
	// shift (e.g. into pre-doors setup time) without having to
	// edit the form. Best-effort: a load error degrades to bounds
	// based purely on shift times. We also compute a conf-wide
	// "fallback" doors range (widest window across all days that
	// DO have Doors set) so a day that's missing its own Doors row
	// still gets widened to the conf-wide venue-open window.
	infoByDay := map[string]*types.ConfInfo{}
	fallbackDoorsMin, fallbackDoorsMax := -1, -1
	if infos, err := getters.ListConfInfos(ctx, conf.Tag); err != nil {
		ctx.Err.Printf("/%s/volcoord/shifts list confinfos (continuing): %s", conf.Tag, err.Error())
	} else {
		for _, ci := range infos {
			if ci == nil || ci.Day < 1 {
				continue
			}
			key := dayDateFor(conf, ci.Day).Format("01/02/2006")
			infoByDay[key] = ci
			if ci.Doors == nil {
				continue
			}
			sH := ci.Doors.Start.Hour()
			if fallbackDoorsMin < 0 || sH < fallbackDoorsMin {
				fallbackDoorsMin = sH
			}
			if ci.Doors.End != nil {
				eH := ci.Doors.End.Hour()
				if ci.Doors.End.Minute() > 0 {
					eH++
				}
				if eH > fallbackDoorsMax {
					fallbackDoorsMax = eH
				}
			}
		}
	}

	// Group shifts by day
	groups := make(map[string]*ShiftDayGroup)
	for _, shift := range shifts {
		if shift.ShiftTime == nil {
			continue
		}
		day := shift.DayOf()
		g, ok := groups[day]
		if !ok {
			g = &ShiftDayGroup{
				Date:     day,
				DateDesc: shift.DayOfDesc(),
				MinHour:  24,
				MaxHour:  0,
			}
			groups[day] = g
		}
		g.Shifts = append(g.Shifts, shift)
		startH := shift.ShiftTime.Start.Hour()
		if startH < g.MinHour {
			g.MinHour = startH
		}
		if shift.ShiftTime.End != nil {
			endH := shift.ShiftTime.End.Hour()
			if shift.ShiftTime.End.Minute() > 0 {
				endH++
			}
			if endH > g.MaxHour {
				g.MaxHour = endH
			}
		}
	}

	// Sort each day's shifts and finalize hour ranges
	var dayList []*ShiftDayGroup
	for _, g := range groups {
		sort.Slice(g.Shifts, func(i, j int) bool {
			return g.Shifts[i].ShiftTime.Start.Before(g.Shifts[j].ShiftTime.Start)
		})
		// Widen bounds with doors-open / doors-close from this
		// day's ConfInfo so the gantt covers the full venue-open
		// window even when no shift currently touches the edges.
		// Per-day Doors win when set; otherwise fall back to the
		// conf-wide widest doors window so a day without its own
		// Doors row (common: only Day 1 has a ConfInfo entry)
		// still gets widened.
		dayMin, dayMax := -1, -1
		if ci := infoByDay[g.Date]; ci != nil && ci.Doors != nil {
			dayMin = ci.Doors.Start.Hour()
			if ci.Doors.End != nil {
				dayMax = ci.Doors.End.Hour()
				if ci.Doors.End.Minute() > 0 {
					dayMax++
				}
			}
		}
		if dayMin < 0 {
			dayMin = fallbackDoorsMin
		}
		if dayMax < 0 {
			dayMax = fallbackDoorsMax
		}
		if dayMin >= 0 && dayMin < g.MinHour {
			g.MinHour = dayMin
		}
		if dayMax >= 0 && dayMax > g.MaxHour {
			g.MaxHour = dayMax
		}
		// Pad ranges so the gantt has a little headroom (applied
		// after the doors merge so the result is min(shift, doors)
		// - 1 on the left and max(shift, doors) + 1 on the right).
		if g.MinHour > 0 {
			g.MinHour--
		}
		if g.MaxHour < 24 {
			g.MaxHour++
		}
		if g.MaxHour <= g.MinHour {
			g.MaxHour = g.MinHour + 1
		}
		dayList = append(dayList, g)
	}
	sort.Slice(dayList, func(i, j int) bool {
		return dayList[i].Shifts[0].ShiftTime.Start.Before(dayList[j].Shifts[0].ShiftTime.Start)
	})

	err = ctx.TemplateCache.ExecuteTemplate(w, "volunteers/admin_shifts.tmpl", &VolAdminShiftsPage{
		Conf:       conf,
		Days:       dayList,
		VolMap:     volMap,
		Candidates: candidates,
		JobTypes:   jobs,
		DaysList:   conf.DaysList("days-", true),
		Flash:      r.URL.Query().Get("flash"),
		Year:       helpers.CurrentYear(),
	})
	if err != nil {
		http.Error(w, "Unable to load page", http.StatusInternalServerError)
		ctx.Err.Printf("/%s/volcoord/shifts template failed: %s", conf.Tag, err.Error())
	}
}

func volAdminShiftsRedirect(w http.ResponseWriter, r *http.Request, conf *types.Conf) {
	http.Redirect(w, r, fmt.Sprintf("/%s/volcoord/shifts", conf.Tag), http.StatusSeeOther)
}

func volAdminShiftAssignmentRedirect(w http.ResponseWriter, r *http.Request, conf *types.Conf, shiftRef, message string) {
	target := fmt.Sprintf("/%s/volcoord/shifts?flash=%s#shift-%s", conf.Tag, url.QueryEscape(message), shiftRef)
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func volAdminShiftAssignmentTargets(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) (*types.Conf, *types.WorkShift, *types.Volunteer) {
	conf, err := helpers.FindConf(r, ctx)
	if err != nil {
		handle404(w, r, ctx)
		return nil, nil, nil
	}

	params := mux.Vars(r)
	shiftRef := params["shiftRef"]
	volRef := params["volRef"]
	if volRef == "" {
		limitRequestBody(w, r, maxFormBodyBytes)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad form", http.StatusBadRequest)
			return nil, nil, nil
		}
		volRef = r.FormValue("volRef")
	}
	if shiftRef == "" || volRef == "" {
		http.Error(w, "Missing shift or volunteer", http.StatusBadRequest)
		return nil, nil, nil
	}

	shifts, err := getters.GetShiftsForConf(ctx, conf.Tag)
	if err != nil {
		ctx.Err.Printf("/%s/volcoord/shifts assignment failed to load shifts: %s", conf.Tag, err)
		http.Error(w, "Unable to load shifts", http.StatusInternalServerError)
		return nil, nil, nil
	}
	var shift *types.WorkShift
	for _, candidate := range shifts {
		if candidate.Ref == shiftRef {
			shift = candidate
			break
		}
	}
	if shift == nil {
		handle404(w, r, ctx)
		return nil, nil, nil
	}

	vols, err := getters.ListVolunteersForConf(ctx, conf.Ref)
	if err != nil {
		ctx.Err.Printf("/%s/volcoord/shifts assignment failed to load volunteers: %s", conf.Tag, err)
		http.Error(w, "Unable to load volunteers", http.StatusInternalServerError)
		return nil, nil, nil
	}
	for _, vol := range vols {
		if vol.Ref == volRef {
			return conf, shift, vol
		}
	}

	handle404(w, r, ctx)
	return nil, nil, nil
}

func VolAdminShiftAddVolunteer(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	if id := requireConfVolcoord(w, r, ctx); id == nil {
		return
	}
	conf, shift, vol := volAdminShiftAssignmentTargets(w, r, ctx)
	if vol == nil {
		return
	}
	if vol.Status == "Declined" {
		volAdminShiftAssignmentRedirect(w, r, conf, shift.Ref, "Declined volunteers cannot be assigned to shifts")
		return
	}

	if err := getters.AssignVolunteerToShift(ctx, vol.Ref, shift.Ref); err != nil {
		if errors.Is(err, getters.ErrWorkShiftFull) {
			volAdminShiftAssignmentRedirect(w, r, conf, shift.Ref, "That shift is already full")
			return
		}
		ctx.Err.Printf("/%s/volcoord/shifts add %s to %s failed: %s", conf.Tag, vol.Ref, shift.Ref, err)
		volAdminShiftAssignmentRedirect(w, r, conf, shift.Ref, "Unable to add volunteer")
		return
	}

	if err := notifyScheduledShiftAssignment(ctx, vol, conf, shift.Ref); err != nil {
		http.Error(w, "Shift assigned, but calendar invitation failed: "+err.Error(), http.StatusInternalServerError)
		return
	}

	volAdminShiftAssignmentRedirect(w, r, conf, shift.Ref, vol.Name+" added to "+shift.Name)
}

func VolAdminShiftRemoveVolunteer(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	if id := requireConfVolcoord(w, r, ctx); id == nil {
		return
	}
	conf, shift, vol := volAdminShiftAssignmentTargets(w, r, ctx)
	if vol == nil {
		return
	}

	if err := getters.RemoveVolunteerFromShift(ctx, vol.Ref, shift.Ref); err != nil {
		ctx.Err.Printf("/%s/volcoord/shifts remove %s from %s failed: %s", conf.Tag, vol.Ref, shift.Ref, err)
		volAdminShiftAssignmentRedirect(w, r, conf, shift.Ref, "Unable to remove volunteer")
		return
	}
	if err := cancelShiftCalForVol(ctx, vol, shift.Ref, conf.Tag); err != nil {
		http.Error(w, "Shift removed, but calendar cancellation failed: "+err.Error(), http.StatusInternalServerError)
		return
	}
	volAdminShiftAssignmentRedirect(w, r, conf, shift.Ref, vol.Name+" removed from "+shift.Name)
}

func VolAdminCreateShift(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	if id := requireConfVolcoord(w, r, ctx); id == nil {
		return
	}

	conf, err := helpers.FindConf(r, ctx)
	if err != nil {
		handle404(w, r, ctx)
		return
	}

	limitRequestBody(w, r, maxFormBodyBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	name := r.FormValue("name")
	jobTag := r.FormValue("job_type")
	day := r.FormValue("day")
	startStr := r.FormValue("start_time")
	endStr := r.FormValue("end_time")
	maxVols, _ := strconv.ParseUint(r.FormValue("max_vols"), 10, 32)
	priority, _ := strconv.ParseUint(r.FormValue("priority"), 10, 32)

	if name == "" {
		http.Error(w, "Name required", http.StatusBadRequest)
		return
	}

	start, end, err := parseShiftFormTimes(conf, day, startStr, endStr)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	jobType, _ := getters.GetJobByTag(ctx, jobTag)

	err = getters.CreateShift(ctx, conf, jobType, name, start, end, uint(maxVols), uint(priority))
	if err != nil {
		ctx.Err.Printf("/%s/volcoord/shifts/new failed: %s", conf.Tag, err.Error())
		http.Error(w, "Failed to create shift: "+err.Error(), http.StatusInternalServerError)
		return
	}

	volAdminShiftsRedirect(w, r, conf)
}

func VolAdminUpdateShift(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	if id := requireConfVolcoord(w, r, ctx); id == nil {
		return
	}

	conf, err := helpers.FindConf(r, ctx)
	if err != nil {
		handle404(w, r, ctx)
		return
	}

	shiftRef := mux.Vars(r)["shiftRef"]
	shift, err := getters.GetWorkShiftByRef(ctx, shiftRef)
	if err != nil {
		http.Error(w, "Unable to load shift", http.StatusInternalServerError)
		return
	}
	if shift == nil || shift.Conf == nil || shift.Conf.Ref != conf.Ref {
		http.NotFound(w, r)
		return
	}

	limitRequestBody(w, r, maxFormBodyBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	name := r.FormValue("name")
	jobTag := r.FormValue("job_type")
	day := r.FormValue("day")
	startStr := r.FormValue("start_time")
	endStr := r.FormValue("end_time")
	maxVols, _ := strconv.ParseUint(r.FormValue("max_vols"), 10, 32)
	priority, _ := strconv.ParseUint(r.FormValue("priority"), 10, 32)

	if name == "" {
		http.Error(w, "Name required", http.StatusBadRequest)
		return
	}

	start, end, err := parseShiftFormTimes(conf, day, startStr, endStr)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	jobType, _ := getters.GetJobByTag(ctx, jobTag)

	err = getters.UpdateShift(ctx, shiftRef, name, jobType, start, end, uint(maxVols), uint(priority))
	if err != nil {
		ctx.Err.Printf("/%s/volcoord/shifts/%s/update failed: %s", conf.Tag, shiftRef, err.Error())
		http.Error(w, "Failed to update shift: "+err.Error(), http.StatusInternalServerError)
		return
	}

	if err := dispatchShiftCalAfterReschedule(ctx, conf, shiftRef); err != nil {
		http.Error(w, "Shift saved, but calendar update failed: "+err.Error(), http.StatusInternalServerError)
		return
	}

	volAdminShiftsRedirect(w, r, conf)
}

func VolAdminDeleteShift(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	if id := requireConfVolcoord(w, r, ctx); id == nil {
		return
	}

	conf, err := helpers.FindConf(r, ctx)
	if err != nil {
		handle404(w, r, ctx)
		return
	}

	shiftRef := mux.Vars(r)["shiftRef"]
	if shiftRef == "" {
		http.Error(w, "shift required", http.StatusBadRequest)
		return
	}
	shifts, err := getters.GetShiftsForConf(ctx, conf.Tag)
	if err != nil {
		ctx.Err.Printf("/%s/volcoord/shifts/%s/delete load shifts failed: %s", conf.Tag, shiftRef, err.Error())
		http.Error(w, "Unable to load shifts", http.StatusInternalServerError)
		return
	}
	found := false
	for _, shift := range shifts {
		if shift != nil && shift.Ref == shiftRef {
			found = true
			break
		}
	}
	if !found {
		http.Error(w, "shift not found", http.StatusNotFound)
		return
	}
	if err := cancelDeletedShift(ctx, conf, shifts, shiftRef); err != nil {
		http.Error(w, "Calendar cancellations failed; shift was not deleted: "+err.Error(), http.StatusInternalServerError)
		return
	}

	if err := getters.DeleteShift(ctx, shiftRef); err != nil {
		ctx.Err.Printf("/%s/volcoord/shifts/%s/delete failed: %s", conf.Tag, shiftRef, err.Error())
		http.Error(w, "Failed to delete shift: "+err.Error(), http.StatusInternalServerError)
		return
	}

	volAdminShiftsRedirect(w, r, conf)
}

// VolShiftReschedule handles drag/resize gestures on the gantt UI at
// /{conf}/volcoord/shifts. JSON body: {day, startMin, endMin}. Day is
// either "01/02/2006" (matches ShiftDayGroup.Date) or "2006-01-02";
// startMin/endMin are minutes from midnight in conf-local time. Only
// the ShiftTime property gets patched — Name / JobType / MaxVols /
// Priority / Assignees stay as-is so a concurrent edit-form save
// elsewhere doesn't get clobbered.
func VolShiftReschedule(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	if id := requireConfVolcoord(w, r, ctx); id == nil {
		return
	}
	conf, err := helpers.FindConf(r, ctx)
	if err != nil {
		handle404(w, r, ctx)
		return
	}
	shiftRef := mux.Vars(r)["shiftRef"]
	shift, err := getters.GetWorkShiftByRef(ctx, shiftRef)
	if err != nil {
		http.Error(w, "Unable to load shift", http.StatusInternalServerError)
		return
	}
	if shift == nil || shift.Conf == nil || shift.Conf.Ref != conf.Ref {
		http.NotFound(w, r)
		return
	}

	var req struct {
		Day      string `json:"day"`
		StartMin int    `json:"startMin"`
		EndMin   int    `json:"endMin"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if req.EndMin <= req.StartMin {
		http.Error(w, "endMin must be after startMin", http.StatusBadRequest)
		return
	}

	loc := conf.Loc()
	var day time.Time
	if t, e := time.ParseInLocation("01/02/2006", req.Day, loc); e == nil {
		day = t
	} else if t, e := time.ParseInLocation("2006-01-02", req.Day, loc); e == nil {
		day = t
	} else {
		http.Error(w, "bad day format", http.StatusBadRequest)
		return
	}
	start := day.Add(time.Duration(req.StartMin) * time.Minute)
	end := day.Add(time.Duration(req.EndMin) * time.Minute)

	if err := getters.UpdateShiftTimes(ctx, shiftRef, start, end); err != nil {
		ctx.Err.Printf("/%s/volcoord/shifts/%s/reschedule: %s", conf.Tag, shiftRef, err)
		http.Error(w, "update failed", http.StatusInternalServerError)
		return
	}

	// Auto-fire calendar update for every assignee on this
	// shift. Hash check inside dispatch suppresses email when
	// the time genuinely didn't change (same start/end after a
	// no-op drag); changed times bump SEQUENCE on the
	// assignees' calendars. Report delivery failures after saving the time.
	if err := dispatchShiftCalAfterReschedule(ctx, conf, shiftRef); err != nil {
		http.Error(w, "Shift saved, but calendar update failed: "+err.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
}

// dispatchShiftCalAfterReschedule looks up the freshly-updated
// shift, resolves its assignees to (email, name) attendees, and
// fans the cal-invite update to each via DispatchShiftICS. force=
// false so the hash check inside dispatch silently skips when
// times didn't actually move.
func dispatchShiftCalAfterReschedule(ctx *config.AppContext, conf *types.Conf, shiftRef string) error {
	shifts, err := getters.GetShiftsForConf(ctx, conf.Tag)
	if err != nil {
		ctx.Err.Printf("shift cal-fire: load shifts %s: %s", conf.Tag, err)
		return err
	}
	var shift *types.WorkShift
	for _, s := range shifts {
		if s != nil && s.Ref == shiftRef {
			shift = s
			break
		}
	}
	if shift == nil || shift.ShiftTime == nil || shift.ShiftTime.End == nil {
		return nil
	}
	if len(shift.AssigneesRef) == 0 {
		return nil
	}

	vols, err := getters.ListVolunteersForConf(ctx, conf.Ref)
	if err != nil {
		ctx.Err.Printf("shift cal-fire: load vols %s: %s", conf.Tag, err)
		return err
	}
	volByRef := make(map[string]ics.Attendee, len(vols))
	for _, v := range vols {
		if v == nil || v.Email == "" {
			continue
		}
		volByRef[v.Ref] = ics.Attendee{Email: v.Email, Name: v.Name}
	}
	recipients := make([]ics.Attendee, 0, len(shift.AssigneesRef))
	for _, ref := range shift.AssigneesRef {
		if a, ok := volByRef[ref]; ok {
			recipients = append(recipients, a)
		}
	}
	if len(recipients) == 0 {
		return nil
	}
	return DispatchShiftICS(ctx, shift, conf, recipients, kindRequest, false)
}

// AdminGifts renders /{conf}/admin/gifts — the per-event Speaker
// Gifts list. Conf is in the URL (no dropdown), auth gated by
// requireConfStaff. Each row is one speaker (deduped — a speaker
// on multiple talks appears once, with the clipart from their
// illustrated talk with the fewest co-speakers; usable panel artwork
// beats a solo talk without artwork. Ties break on first-encountered. {conf}-staff volunteers
// also appear, using the conf's leading.png as their gift clipart.
func AdminGifts(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	if id := requireConfStaff(w, r, ctx); id == nil {
		return
	}
	conf, err := helpers.FindConf(r, ctx)
	if err != nil || conf == nil {
		handle404(w, r, ctx)
		return
	}
	filePath := r.URL.Query().Get("filepath")

	talks, err := getters.GetTalksFor(ctx, conf.Tag)
	if err != nil {
		http.Error(w, "Unable to load talks", http.StatusInternalServerError)
		ctx.Err.Printf("/%s/admin/gifts get talks: %s", conf.Tag, err)
		return
	}

	rows := speakerGiftRows(talks, staffSpeakersForConf(ctx, conf.Tag))

	if err := ctx.TemplateCache.ExecuteTemplate(w, "talks/gifts.tmpl", &TalksGiftsPage{
		Conf:     conf,
		Rows:     rows,
		FilePath: filePath,
		Year:     helpers.CurrentYear(),
	}); err != nil {
		http.Error(w, "Unable to load page", http.StatusInternalServerError)
		ctx.Err.Printf("/%s/admin/gifts template: %s", conf.Tag, err)
	}
}

func speakerAdminRows(ctx *config.AppContext, conf *types.Conf) ([]*SpeakerRow, error) {
	// Iterate Proposals (filtered to this conf) so each row carries
	// the proposal IDs directly. Each SpeakerConf on a proposal
	// contributes one (speaker, talk) pair; first-seen also pulls
	// per-conf overrides from the SpeakerConf.
	proposals := loadConfProposals(ctx, conf)
	rowByID := make(map[string]*SpeakerRow)
	for _, p := range proposals {
		if p == nil {
			continue
		}
		for _, sc := range resolveProposalSpeakers(p, ctx) {
			if sc == nil || sc.Speaker == nil {
				continue
			}
			sp := sc.Speaker
			row, ok := rowByID[sp.ID]
			if !ok {
				row = &SpeakerRow{
					ID:            sp.ID,
					Name:          sp.Name,
					Email:         sp.Email,
					Signal:        sp.Signal,
					Photo:         sp.Photo,
					Company:       sp.Company,
					OrgLogo:       sp.OrgLogo,
					SpeakerConfID: sc.ID,
					ComingFrom:    sc.ComingFrom,
					FeaturedRank:  sc.FeaturedRank,
				}
				if sc.Company != "" {
					row.Company = sc.Company
				}
				if sc.OrgPhoto != "" {
					row.OrgLogo = sc.OrgPhoto
				}
				rowByID[sp.ID] = row
			}
			row.Talks = append(row.Talks, &SpeakerRowTalk{
				ProposalID: p.ID,
				Title:      p.Title,
				Status:     p.Status,
			})
			if p.Status == StatusAccepted || p.Status == StatusScheduled {
				row.FeaturedEligible = true
				if row.FeaturedTalkTitle == "" {
					row.FeaturedTalkTitle = p.Title
				}
			}
			if mostAdvancedProposalStatus(p.Status, row.MostAdvancedStatus) == p.Status {
				row.MostAdvancedStatus = p.Status
			}
			if p.Status == StatusScheduled {
				row.Scheduled = true
			}
			if row.CardURL == "" {
				ct, err := getters.GetConfTalkByProposal(ctx, p.ID)
				if err != nil {
					return nil, fmt.Errorf("conftalk %s: %w", p.ID, err)
				}
				if ct != nil {
					row.Scheduled = true
					row.CardURL = SpeakerCardURL(ctx, conf.Tag, "insta", sp.ID, ct.ID)
				}
			}
		}
	}
	rows := make([]*SpeakerRow, 0, len(rowByID))
	for _, r := range rowByID {
		// Mark speakers whose only attachments are soft statuses
		// so the page-level filter can collapse them.
		if len(r.Talks) > 0 {
			allSoft := true
			for _, t := range r.Talks {
				if t.Status != "Waitlisted" && t.Status != "Invited" {
					allSoft = false
					break
				}
			}
			r.OnlySoftStatuses = allSoft
		}
		rows = append(rows, r)
	}

	sort.SliceStable(rows, func(i, j int) bool {
		return rows[i].Name < rows[j].Name
	})
	return rows, nil
}

func featuredSpeakerSlots(rows []*SpeakerRow) []*FeaturedSpeakerSlot {
	slots := make([]*FeaturedSpeakerSlot, 6)
	for i := range slots {
		slots[i] = &FeaturedSpeakerSlot{Slot: i + 1}
	}
	for _, row := range rows {
		if row == nil || row.FeaturedRank < 1 || row.FeaturedRank > 6 {
			continue
		}
		slots[row.FeaturedRank-1].SelectedSpeakerConfID = row.SpeakerConfID
	}
	return slots
}

func SpeakerAdmin(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	id := requireConfStaff(w, r, ctx)
	if id == nil {
		return
	}

	conf, err := helpers.FindConf(r, ctx)
	if err != nil {
		handle404(w, r, ctx)
		return
	}

	rows, err := speakerAdminRows(ctx, conf)
	if err != nil {
		ctx.Err.Printf("/%s/speakers load rows: %s", conf.Tag, err)
		http.Error(w, "Unable to load speakers", http.StatusInternalServerError)
		return
	}

	err = ctx.TemplateCache.ExecuteTemplate(w, "talks/speakers.tmpl", &SpeakerAdminPage{
		Conf:          conf,
		Rows:          rows,
		FeaturedSlots: featuredSpeakerSlots(rows),
		FlashMessage:  r.URL.Query().Get("flash"),
		IsConfAdmin:   id.HasRoleForConf(conf.Tag, auth.RoleAdmin),
		Year:          helpers.CurrentYear(),
		EmailCompose: &EmailComposeData{
			Title:            "Email Selected Speakers",
			Description:      "Write a one-off email to speakers. Uses Go template syntax.",
			TitlePlaceholder: "Subject line",
			BodyPlaceholder:  "Hi {{ .Speaker.Name }},\n\nLooking forward to your talk at {{ .Conf.Desc }}...",
			Fields: []EmailFieldGroup{
				fieldGroup(".Speaker", types.Speaker{}, false),
				fieldGroup(".Conf", types.Conf{}, false),
				fieldGroup(".Talks", types.Talk{}, true),
			},
		},
	})
	if err != nil {
		http.Error(w, "Unable to load page", http.StatusInternalServerError)
		ctx.Err.Printf("/talks/speakers template failed: %s", err.Error())
	}
}

func SpeakerAdminFeatured(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	if id := requireConfAdmin(w, r, ctx); id == nil {
		return
	}
	conf, err := helpers.FindConf(r, ctx)
	if err != nil {
		handle404(w, r, ctx)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Redirect(w, r, fmt.Sprintf("/%s/admin/speakers?flash=%s", conf.Tag, url.QueryEscape("Unable to read featured speaker form.")), http.StatusSeeOther)
		return
	}

	rows, err := speakerAdminRows(ctx, conf)
	if err != nil {
		ctx.Err.Printf("/%s/admin/speakers/featured load rows: %s", conf.Tag, err)
		http.Redirect(w, r, fmt.Sprintf("/%s/admin/speakers?flash=%s", conf.Tag, url.QueryEscape("Unable to load speakers.")), http.StatusSeeOther)
		return
	}

	allSpeakerConfs := make(map[string]bool, len(rows))
	eligibleSpeakerConfs := make(map[string]bool, len(rows))
	for _, row := range rows {
		if row == nil || row.SpeakerConfID == "" {
			continue
		}
		allSpeakerConfs[row.SpeakerConfID] = true
		if row.FeaturedEligible {
			eligibleSpeakerConfs[row.SpeakerConfID] = true
		}
	}

	selectedBySlot := make(map[int]string, 6)
	seen := map[string]int{}
	for slot := 1; slot <= 6; slot++ {
		field := fmt.Sprintf("featured_slot_%d", slot)
		speakerConfID := strings.TrimSpace(r.PostForm.Get(field))
		if speakerConfID == "" {
			continue
		}
		if !eligibleSpeakerConfs[speakerConfID] {
			http.Redirect(w, r, fmt.Sprintf("/%s/admin/speakers?flash=%s", conf.Tag, url.QueryEscape("Featured speakers must have an accepted or scheduled proposal for this event.")), http.StatusSeeOther)
			return
		}
		if prevSlot, ok := seen[speakerConfID]; ok {
			http.Redirect(w, r, fmt.Sprintf("/%s/admin/speakers?flash=%s", conf.Tag, url.QueryEscape(fmt.Sprintf("The same speaker is selected for slots %d and %d.", prevSlot, slot))), http.StatusSeeOther)
			return
		}
		seen[speakerConfID] = slot
		selectedBySlot[slot] = speakerConfID
	}

	for speakerConfID := range allSpeakerConfs {
		if err := getters.UpdateSpeakerConfFeaturedRank(ctx, speakerConfID, 0); err != nil {
			ctx.Err.Printf("/%s/admin/speakers/featured clear %s: %s", conf.Tag, speakerConfID, err)
			http.Redirect(w, r, fmt.Sprintf("/%s/admin/speakers?flash=%s", conf.Tag, url.QueryEscape("Unable to clear existing featured speakers.")), http.StatusSeeOther)
			return
		}
	}
	for slot, speakerConfID := range selectedBySlot {
		if err := getters.UpdateSpeakerConfFeaturedRank(ctx, speakerConfID, slot); err != nil {
			ctx.Err.Printf("/%s/admin/speakers/featured set %s -> %d: %s", conf.Tag, speakerConfID, slot, err)
			http.Redirect(w, r, fmt.Sprintf("/%s/admin/speakers?flash=%s", conf.Tag, url.QueryEscape("Unable to save featured speaker slots.")), http.StatusSeeOther)
			return
		}
	}

	http.Redirect(w, r, fmt.Sprintf("/%s/admin/speakers?flash=%s", conf.Tag, url.QueryEscape("Featured speakers updated.")), http.StatusSeeOther)
}

func mostAdvancedProposalStatus(a, b string) string {
	if proposalStatusRank(a) >= proposalStatusRank(b) {
		return a
	}
	return b
}

func proposalStatusRank(status string) int {
	switch status {
	case StatusScheduled:
		return 70
	case StatusAccepted:
		return 60
	case "Invited":
		return 50
	case "Waitlisted", "Waitlist":
		return 40
	case "InReview":
		return 30
	case "Applied":
		return 20
	case "TheyDecline", "WeDecline", "Rejected", "Declined":
		return 10
	case "":
		return 0
	default:
		return 1
	}
}

func SpeakerAdminBulkEmail(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	if id := requireConfAdmin(w, r, ctx); id == nil {
		return
	}

	conf, err := helpers.FindConf(r, ctx)
	if err != nil {
		handle404(w, r, ctx)
		return
	}

	limitRequestBody(w, r, maxFormBodyBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	speakerRefs := r.Form["speaker_refs"]

	title := r.FormValue("title")
	body := r.FormValue("body")
	if title == "" || body == "" {
		http.Redirect(w, r, fmt.Sprintf("/%s/admin/speakers?flash=Title+and+body+required", conf.Tag), http.StatusSeeOther)
		return
	}

	// For test mode, don't require speaker selection
	testEmail := r.FormValue("test_email")
	isTest := r.FormValue("send_test") == "1" && testEmail != ""

	if len(speakerRefs) == 0 && !isTest {
		http.Redirect(w, r, fmt.Sprintf("/%s/admin/speakers?flash=No+speakers+selected", conf.Tag), http.StatusSeeOther)
		return
	}

	talks, err := getters.GetTalksFor(ctx, conf.Tag)
	if err != nil {
		http.Error(w, "Unable to load talks", http.StatusInternalServerError)
		return
	}

	// Build speaker ID -> speaker and speaker ID -> talks maps
	speakerMap := make(map[string]*types.Speaker)
	speakerTalks := make(map[string][]*types.Talk)
	for _, talk := range talks {
		for _, s := range talk.Speakers {
			speakerMap[s.ID] = s
			speakerTalks[s.ID] = append(speakerTalks[s.ID], talk)
		}
	}

	refSet := make(map[string]bool, len(speakerRefs))
	for _, ref := range speakerRefs {
		refSet[ref] = true
	}

	if isTest {
		// Use first selected speaker, or first available if none selected
		var testSpeaker *types.Speaker
		var testTalks []*types.Talk
		for id, speaker := range speakerMap {
			if len(refSet) == 0 || refSet[id] {
				testSpeaker = speaker
				testTalks = speakerTalks[id]
				break
			}
		}
		if testSpeaker == nil {
			http.Redirect(w, r, fmt.Sprintf("/%s/admin/speakers?flash=No+speakers+available+for+test", conf.Tag), http.StatusSeeOther)
			return
		}
		ts := *testSpeaker
		ts.Email = testEmail
		_, err := emails.SendCustomToSpeaker(ctx, &ts, conf, testTalks, title, body)
		if err != nil {
			ctx.Err.Printf("/%s/admin/speakers/email test -> %s failed: %s", conf.Tag, testEmail, err)
			http.Redirect(w, r, fmt.Sprintf("/%s/admin/speakers?flash=Test+email+failed", conf.Tag), http.StatusSeeOther)
			return
		}
		http.Redirect(w, r, fmt.Sprintf("/%s/admin/speakers?flash=Test+sent+to+%s", conf.Tag, testEmail), http.StatusSeeOther)
		return
	}

	sent := 0
	for id, speaker := range speakerMap {
		if !refSet[id] {
			continue
		}
		if speaker.Email == "" {
			continue
		}
		_, err := emails.SendCustomToSpeaker(ctx, speaker, conf, speakerTalks[id], title, body)
		if err != nil {
			ctx.Err.Printf("/%s/admin/speakers/email -> %s failed: %s", conf.Tag, speaker.Email, err)
			continue
		}
		sent++
	}

	flash := fmt.Sprintf("Sent+to+%d+of+%d+speakers", sent, len(speakerRefs))
	http.Redirect(w, r, fmt.Sprintf("/%s/admin/speakers?flash=%s", conf.Tag, flash), http.StatusSeeOther)
}

func AdminSpeakerRefreshCards(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	if id := requireConfAdmin(w, r, ctx); id == nil {
		return
	}
	if !ctx.InProduction {
		http.Redirect(w, r, fmt.Sprintf("/%s/admin/speakers?flash=%s", mux.Vars(r)["conf"], url.QueryEscape("Social card updates are disabled outside production.")), http.StatusSeeOther)
		return
	}
	conf, err := helpers.FindConf(r, ctx)
	if err != nil {
		handle404(w, r, ctx)
		return
	}
	speakerID := strings.TrimSpace(mux.Vars(r)["speakerID"])
	if speakerID == "" {
		http.Redirect(w, r, fmt.Sprintf("/%s/admin/speakers?flash=Missing+speaker", conf.Tag), http.StatusSeeOther)
		return
	}
	talks, err := talksForSpeakerMediaRefresh(ctx, conf, speakerID)
	if err != nil {
		ctx.Err.Printf("/%s/admin/speakers/%s/refresh-cards: %s", conf.Tag, speakerID, err)
		http.Redirect(w, r, fmt.Sprintf("/%s/admin/speakers?flash=%s", conf.Tag, url.QueryEscape("Refresh failed: "+err.Error())), http.StatusSeeOther)
		return
	}
	if len(talks) == 0 {
		http.Redirect(w, r, fmt.Sprintf("/%s/admin/speakers?flash=No+social+cards+for+speaker", conf.Tag), http.StatusSeeOther)
		return
	}
	go RefreshTalkCardsForceOpt(ctx, talks, true)
	http.Redirect(w, r, fmt.Sprintf("/%s/admin/speakers?flash=%s", conf.Tag, url.QueryEscape(fmt.Sprintf("Queued card refresh for %d talk(s).", len(talks)))), http.StatusSeeOther)
}

func SpeakerAdminNew(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	if id := requireConfAdmin(w, r, ctx); id == nil {
		return
	}
	conf, err := helpers.FindConf(r, ctx)
	if err != nil {
		handle404(w, r, ctx)
		return
	}
	backURL := fmt.Sprintf("/%s/admin/speakers", conf.Tag)
	formAction := fmt.Sprintf("/%s/admin/speakers/new", conf.Tag)
	if r.Method == http.MethodPost {
		adminCreateSpeakerPOST(w, r, ctx, conf, backURL)
		return
	}
	page := &EditSpeakerPage{
		Mode:       "create",
		IsAdmin:    true,
		BackURL:    backURL,
		FormAction: formAction,
		Year:       helpers.CurrentYear(),
	}
	if err := ctx.TemplateCache.ExecuteTemplate(w, "dashboard_edit_speaker.tmpl", page); err != nil {
		ctx.Err.Printf("/%s/admin/speakers/new render: %s", conf.Tag, err)
		http.Error(w, "render failed", http.StatusInternalServerError)
	}
}

func adminCreateSpeakerPOST(w http.ResponseWriter, r *http.Request, ctx *config.AppContext, conf *types.Conf, backURL string) {
	limitRequestBody(w, r, maxMultipartBodyBytes)
	if err := r.ParseMultipartForm(maxUploadFileBytes); err != nil {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
	}
	name := strings.TrimSpace(r.FormValue("Name"))
	email := strings.TrimSpace(r.FormValue("Email"))
	if name == "" || email == "" {
		http.Redirect(w, r, fmt.Sprintf("/%s/admin/speakers/new?flash=%s", conf.Tag, url.QueryEscape("Name and email are required.")), http.StatusSeeOther)
		return
	}
	existing, err := getters.GetPersonByEmail(ctx, email)
	if err != nil {
		ctx.Err.Printf("/%s/admin/speakers/new lookup %s: %s", conf.Tag, email, err)
		http.Redirect(w, r, fmt.Sprintf("/%s/admin/speakers/new?flash=%s", conf.Tag, url.QueryEscape("Speaker lookup failed: "+err.Error())), http.StatusSeeOther)
		return
	}
	if existing != nil {
		sp := existing
		flash := "Speaker already exists for " + email + ". Edit the existing profile, then attach them to a proposal."
		http.Redirect(w, r, fmt.Sprintf("/%s/admin/speakers/%s/edit?flash=%s", conf.Tag, sp.ID, url.QueryEscape(flash)), http.StatusSeeOther)
		return
	}
	picRaw, picContentType, picExt, picErr := readMultipartFile(r, "PicFile")
	hasNewPic := picErr == nil && len(picRaw) > 0
	if picErr != nil && picErr != http.ErrMissingFile {
		ctx.Err.Printf("/%s/admin/speakers/new read pic: %s", conf.Tag, picErr)
		http.Redirect(w, r, fmt.Sprintf("/%s/admin/speakers/new?flash=%s", conf.Tag, url.QueryEscape("Photo upload failed.")), http.StatusSeeOther)
		return
	}
	logoRaw, logoContentType, logoExt, logoErr := readMultipartLogoFile(r, "OrgLogoFile")
	if logoErr != nil && logoErr != http.ErrMissingFile {
		http.Error(w, "Invalid organization logo. Please upload an image up to 10 MB.", http.StatusBadRequest)
		return
	}
	logoPath := ""
	if len(logoRaw) > 0 {
		logoPath = imgproc.ShortID(logoRaw) + logoExt
	}
	in := getters.SpeakerInput{
		OrgLogo:       logoPath,
		AvailToHire:   r.FormValue("AvailToHire") == "on",
		LookingToHire: r.FormValue("LookingToHire") == "on",
		Company:       strings.TrimSpace(r.FormValue("Company")),
		Name:          name,
		Email:         email,
		Phone:         strings.TrimSpace(r.FormValue("Phone")),
		Signal:        strings.TrimSpace(r.FormValue("Signal")),
		Telegram:      strings.TrimSpace(r.FormValue("Telegram")),
		Twitter:       strings.TrimSpace(r.FormValue("Twitter")),
		Nostr:         strings.TrimSpace(r.FormValue("Nostr")),
		Github:        strings.TrimSpace(r.FormValue("Github")),
		Instagram:     strings.TrimSpace(r.FormValue("Instagram")),
		LinkedIn:      strings.TrimSpace(r.FormValue("LinkedIn")),
		LeetCode:      strings.TrimSpace(r.FormValue("LeetCode")),
		Website:       strings.TrimSpace(r.FormValue("Website")),
		Bio:           strings.TrimSpace(r.FormValue("Bio")),
		TShirt:        validShirtCode(strings.TrimSpace(r.FormValue("TShirt"))),
	}
	if hasNewPic {
		in.Photo = imgproc.ShortID(picRaw) + picExt
	}
	speakerID, err := getters.CreateSpeaker(ctx, in)
	if err != nil {
		ctx.Err.Printf("/%s/admin/speakers/new create %s: %s", conf.Tag, email, err)
		http.Redirect(w, r, fmt.Sprintf("/%s/admin/speakers/new?flash=%s", conf.Tag, url.QueryEscape("Create failed: "+err.Error())), http.StatusSeeOther)
		return
	}
	if len(logoRaw) > 0 {
		go newPhotoPipeline(ctx).mirrorOrgLogoToSpaces(logoRaw, logoContentType, logoExt)
	}
	if hasNewPic {
		go newPhotoPipeline(ctx).mirrorPicToSpaces(picRaw, picContentType, picExt)
	}
	http.Redirect(w, r, backURL+"?flash="+url.QueryEscape("Speaker created. Attach them to a proposal from the proposal editor. ID: "+speakerID), http.StatusSeeOther)
}

func SpeakerAdminEdit(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	if id := requireConfAdmin(w, r, ctx); id == nil {
		return
	}
	conf, err := helpers.FindConf(r, ctx)
	if err != nil {
		handle404(w, r, ctx)
		return
	}
	speakerID := mux.Vars(r)["speakerID"]
	if !speakerIsOnConf(ctx, conf, speakerID) {
		http.Error(w, "speaker is not attached to this event", http.StatusForbidden)
		return
	}
	sp, err := getters.FetchSpeakerByID(ctx, speakerID)
	if err != nil {
		ctx.Err.Printf("/%s/admin/speakers/%s/edit load: %s", conf.Tag, speakerID, err)
		http.Error(w, "speaker lookup failed", http.StatusInternalServerError)
		return
	}
	if sp == nil {
		http.NotFound(w, r)
		return
	}

	backURL := fmt.Sprintf("/%s/admin/speakers", conf.Tag)
	formAction := fmt.Sprintf("/%s/admin/speakers/%s/edit", conf.Tag, speakerID)
	if r.Method == http.MethodPost {
		adminUpdateSpeakerPOST(w, r, ctx, conf, sp, backURL)
		return
	}
	page := &EditSpeakerPage{
		Speaker:      sp,
		Mode:         "edit",
		FlashMessage: r.URL.Query().Get("flash"),
		IsAdmin:      true,
		BackURL:      backURL,
		FormAction:   formAction,
		Year:         helpers.CurrentYear(),
	}
	if hasPublicWhoIsProfile(ctx, sp) {
		page.PublicURL = whoIsPublicPath(ctx, sp)
	}
	if err := ctx.TemplateCache.ExecuteTemplate(w, "dashboard_edit_speaker.tmpl", page); err != nil {
		ctx.Err.Printf("/%s/admin/speakers/%s/edit render: %s", conf.Tag, speakerID, err)
		http.Error(w, "render failed", http.StatusInternalServerError)
	}
}

func adminUpdateSpeakerPOST(w http.ResponseWriter, r *http.Request, ctx *config.AppContext, conf *types.Conf, sp *types.Speaker, backURL string) {
	limitRequestBody(w, r, maxMultipartBodyBytes)
	if err := r.ParseMultipartForm(maxUploadFileBytes); err != nil {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
	}
	picRaw, picContentType, picExt, picErr := readMultipartFile(r, "PicFile")
	hasNewPic := picErr == nil && len(picRaw) > 0
	if picErr != nil && picErr != http.ErrMissingFile {
		ctx.Err.Printf("/%s/admin/speakers/%s/edit read pic: %s", conf.Tag, sp.ID, picErr)
		http.Redirect(w, r, backURL+"?flash="+url.QueryEscape("Photo upload failed."), http.StatusSeeOther)
		return
	}
	name := strings.TrimSpace(r.FormValue("Name"))
	if name == "" {
		http.Redirect(w, r, backURL+"?flash="+url.QueryEscape("Name is required."), http.StatusSeeOther)
		return
	}
	logoRaw, logoContentType, logoExt, logoErr := readMultipartLogoFile(r, "OrgLogoFile")
	if logoErr != nil && logoErr != http.ErrMissingFile {
		http.Error(w, "Invalid organization logo. Please upload an image up to 10 MB.", http.StatusBadRequest)
		return
	}
	logoPath := ""
	if len(logoRaw) > 0 {
		logoPath = imgproc.ShortID(logoRaw) + logoExt
	}
	up := getters.SpeakerUpdate{
		OrgLogo:         logoPath,
		AvailToHire:     r.FormValue("AvailToHire") == "on",
		LookingToHire:   r.FormValue("LookingToHire") == "on",
		HiringFieldsSet: r.PostForm.Has("HiringFieldsSet"),
		Company:         strings.TrimSpace(r.FormValue("Company")),
		CompanySet:      r.PostForm.Has("Company"),
		Name:            name,
		Phone:           strings.TrimSpace(r.FormValue("Phone")),
		Signal:          strings.TrimSpace(r.FormValue("Signal")),
		Telegram:        strings.TrimSpace(r.FormValue("Telegram")),
		Twitter:         strings.TrimSpace(r.FormValue("Twitter")),
		Nostr:           strings.TrimSpace(r.FormValue("Nostr")),
		Github:          strings.TrimSpace(r.FormValue("Github")),
		Instagram:       strings.TrimSpace(r.FormValue("Instagram")),
		LinkedIn:        strings.TrimSpace(r.FormValue("LinkedIn")),
		LeetCode:        strings.TrimSpace(r.FormValue("LeetCode")),
		Website:         strings.TrimSpace(r.FormValue("Website")),
		Bio:             strings.TrimSpace(r.FormValue("Bio")),
		BioSet:          true,
		TShirt:          validShirtCode(strings.TrimSpace(r.FormValue("TShirt"))),
	}
	if hasNewPic {
		up.Photo = imgproc.ShortID(picRaw) + picExt
	}
	if err := getters.UpdateSpeaker(ctx, sp.ID, up); err != nil {
		ctx.Err.Printf("/%s/admin/speakers/%s/edit update: %s", conf.Tag, sp.ID, err)
		http.Redirect(w, r, backURL+"?flash="+url.QueryEscape("Update failed: "+err.Error()), http.StatusSeeOther)
		return
	}
	if len(logoRaw) > 0 {
		go newPhotoPipeline(ctx).mirrorOrgLogoToSpaces(logoRaw, logoContentType, logoExt)
	}
	invalidateWhoIsDirectoryCache()
	if hasNewPic {
		go newPhotoPipeline(ctx).mirrorPicToSpaces(picRaw, picContentType, picExt)
	}
	http.Redirect(w, r, backURL+"?flash="+url.QueryEscape("Speaker info updated."), http.StatusSeeOther)
}

func SpeakerConfAdminEdit(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	if id := requireConfAdmin(w, r, ctx); id == nil {
		return
	}
	conf, err := helpers.FindConf(r, ctx)
	if err != nil {
		handle404(w, r, ctx)
		return
	}
	speakerConfID := mux.Vars(r)["speakerConfID"]
	sc, err := getters.FetchSpeakerConfWithSpeaker(ctx, speakerConfID)
	if err != nil {
		ctx.Err.Printf("/%s/admin/speakerconfs/%s/edit load: %s", conf.Tag, speakerConfID, err)
		http.Error(w, "speaker conf lookup failed", http.StatusInternalServerError)
		return
	}
	if sc == nil {
		http.NotFound(w, r)
		return
	}
	if scConf := speakerConfConf(sc); scConf == nil || scConf.Tag != conf.Tag {
		http.Error(w, "speaker conf is not attached to this event", http.StatusForbidden)
		return
	}

	backURL := fmt.Sprintf("/%s/admin/speakers", conf.Tag)
	formAction := fmt.Sprintf("/%s/admin/speakerconfs/%s/edit", conf.Tag, speakerConfID)
	if r.Method == http.MethodPost {
		adminUpdateSpeakerConfPOST(w, r, ctx, conf, sc, backURL)
		return
	}

	var returning bool
	if sc.Speaker != nil && sc.Speaker.Email != "" {
		if reg, err := getters.EmailHasRegistration(ctx, sc.Speaker.Email); err == nil {
			returning = reg
		}
	}
	rsvpDayList := conf.DaysList("", true)
	rsvpFor := ""
	if len(rsvpDayList) > 0 {
		rsvpFor = rsvpDayList[0].ItemDesc
	}
	page := &EditSpeakerConfPage{
		SpeakerConf:         sc,
		Conf:                conf,
		Locked:              false,
		DaysList:            conf.DaysList("", false),
		RecordingOptions:    helpers.GetRecordingOptions(),
		IsReturningAttendee: returning,
		RSVPFor:             rsvpFor,
		IsAdmin:             true,
		BackURL:             backURL,
		FormAction:          formAction,
		Year:                helpers.CurrentYear(),
	}
	if err := ctx.TemplateCache.ExecuteTemplate(w, "dashboard_edit_speakerconf.tmpl", page); err != nil {
		ctx.Err.Printf("/%s/admin/speakerconfs/%s/edit render: %s", conf.Tag, speakerConfID, err)
		http.Error(w, "render failed", http.StatusInternalServerError)
	}
}

func adminUpdateSpeakerConfPOST(w http.ResponseWriter, r *http.Request, ctx *config.AppContext, conf *types.Conf, sc *types.SpeakerConf, backURL string) {
	limitRequestBody(w, r, maxMultipartBodyBytes)
	if err := r.ParseMultipartForm(maxUploadFileBytes); err != nil {
		ctx.Err.Printf("/%s/admin/speakerconfs/%s/edit parseform: %s", conf.Tag, sc.ID, err)
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	fields := getters.SpeakerConfFields{
		Company:      strings.TrimSpace(r.PostForm.Get("Company")),
		OrgID:        strings.TrimSpace(r.PostForm.Get("OrgID")),
		ComingFrom:   strings.TrimSpace(r.PostForm.Get("ComingFrom")),
		Availability: r.PostForm["Availability"],
		RecordOK:     strings.TrimSpace(r.PostForm.Get("RecordOK")),
		Visa:         strings.TrimSpace(r.PostForm.Get("Visa")),
		FirstEvent:   r.PostForm.Get("FirstEvent") == "on",
		DinnerRSVP:   r.PostForm.Get("DinnerRSVP") == "on",
		Sponsor:      r.PostForm.Get("Sponsor") == "on",
	}
	featuredRankRaw := strings.TrimSpace(r.PostForm.Get("FeaturedRank"))
	if featuredRankRaw == "" {
		clearRank := 0
		fields.FeaturedRank = &clearRank
	} else {
		featuredRank, err := strconv.Atoi(featuredRankRaw)
		if err != nil || featuredRank < 1 || featuredRank > 6 {
			http.Redirect(w, r, backURL+"?flash="+url.QueryEscape("Featured speaker slot must be blank or a number from 1 to 6."), http.StatusSeeOther)
			return
		}
		fields.FeaturedRank = &featuredRank
	}
	logoRaw, logoContentType, logoExt, logoErr := readMultipartLogoFile(r, "OrgLogoFile")
	hasLogo := logoErr == nil && len(logoRaw) > 0
	if logoErr != nil && logoErr != http.ErrMissingFile {
		ctx.Err.Printf("/%s/admin/speakerconfs/%s/edit read logo: %s", conf.Tag, sc.ID, logoErr)
		http.Redirect(w, r, backURL+"?flash="+url.QueryEscape("Logo upload failed."), http.StatusSeeOther)
		return
	}
	if hasLogo {
		fields.OrgPhoto = imgproc.ShortID(logoRaw) + logoExt
	}
	if err := getters.UpdateSpeakerConf(ctx, sc.ID, fields); err != nil {
		ctx.Err.Printf("/%s/admin/speakerconfs/%s/edit update: %s", conf.Tag, sc.ID, err)
		http.Redirect(w, r, backURL+"?flash="+url.QueryEscape("Update failed: "+err.Error()), http.StatusSeeOther)
		return
	}
	if hasLogo {
		go newPhotoPipeline(ctx).mirrorOrgLogoToSpaces(logoRaw, logoContentType, logoExt)
	}
	http.Redirect(w, r, backURL+"?flash="+url.QueryEscape("Speaker conf updated."), http.StatusSeeOther)
}

func speakerIsOnConf(ctx *config.AppContext, conf *types.Conf, speakerID string) bool {
	for _, p := range loadConfProposals(ctx, conf) {
		for _, sc := range resolveProposalSpeakers(p, ctx) {
			if sc != nil && sc.Speaker != nil && sc.Speaker.ID == speakerID {
				return true
			}
		}
	}
	return false
}

func RegistrationsAdmin(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	id := requireConfStaff(w, r, ctx)
	if id == nil {
		return
	}

	conf, err := helpers.FindConf(r, ctx)
	if err != nil {
		handle404(w, r, ctx)
		return
	}

	regs, err := getters.FetchRegistrations(ctx, conf.Ref)
	if err != nil {
		http.Error(w, "Unable to load registrations", http.StatusInternalServerError)
		ctx.Err.Printf("/%s/admin/registrations failed: %s", conf.Tag, err.Error())
		return
	}

	rows := registrationAdminRows(regs, conf.Loc())
	attendeeTotals := attachAdminAttendeeDetails(ctx, conf.Ref, rows)

	merchPickups, err := getters.ListShopPickupsForConference(ctx, conf.Ref)
	if err != nil {
		ctx.Err.Printf("/%s/admin/registrations merch pickups: %s", conf.Tag, err)
	}

	onSubExpiry := ""
	if !conf.EndDate.IsZero() {
		onSubExpiry = conf.EndDate.In(conf.Loc()).Format("2006-01-02")
	}
	err = ctx.TemplateCache.ExecuteTemplate(w, "admin/registrations.tmpl", &RegistrationsAdminPage{
		Conf:           conf,
		Registrations:  rows,
		AttendeeTotals: attendeeTotals,
		MerchPickups:   merchPickups,
		FlashMessage:   r.URL.Query().Get("flash"),
		IsConfAdmin:    id.HasRoleForConf(conf.Tag, auth.RoleAdmin),
		Year:           helpers.CurrentYear(),
		EmailCompose: &EmailComposeData{
			Title:            "Email Attendees",
			Description:      "Write a one-off email to registered attendees. Uses Go template syntax.",
			TitlePlaceholder: "Subject line",
			BodyPlaceholder:  "Hi there!\n\nExciting news about {{ .Conf.Desc }}...",
			Fields: []EmailFieldGroup{
				fieldGroup(".Conf", types.Conf{}, false),
			},
			AllowOnSub:  true,
			OnSubExpiry: onSubExpiry,
		},
	})
	if err != nil {
		http.Error(w, "Unable to load page", http.StatusInternalServerError)
		ctx.Err.Printf("/%s/admin/registrations template failed: %s", conf.Tag, err.Error())
	}
}

func registrationAdminRows(regs []*types.Registration, loc *time.Location) []*RegistrationAdminRow {
	if loc == nil {
		loc = time.UTC
	}
	rows := make([]*RegistrationAdminRow, 0, len(regs))
	for _, registration := range regs {
		if registration == nil {
			continue
		}
		row := &RegistrationAdminRow{Registration: registration}
		if registration.CheckedInAt != nil && !registration.CheckedInAt.IsZero() {
			row.CheckedInLabel = registration.CheckedInAt.In(loc).Format("Jan 2, 3:04 PM")
		}
		if registration.RegisteredAt != nil && !registration.RegisteredAt.IsZero() {
			row.RegisteredLabel = registration.RegisteredAt.In(loc).Format("Jan 2, 2006, 3:04 PM")
		}
		if registration.Currency != "" {
			row.PaymentLabel = fmt.Sprintf("%s %.2f", strings.ToUpper(registration.Currency), registration.Amount)
		} else if registration.Amount != 0 {
			row.PaymentLabel = fmt.Sprintf("%.2f", registration.Amount)
		}
		rows = append(rows, row)
	}

	// Keep multiple tickets for one buyer together, with their newest
	// registration first. The admin roster intentionally shows every ticket.
	sort.SliceStable(rows, func(i, j int) bool {
		ei, ej := strings.ToLower(rows[i].Email), strings.ToLower(rows[j].Email)
		if ei != ej {
			return ei < ej
		}
		ti, tj := rows[i].RegisteredAt, rows[j].RegisteredAt
		if ti != nil && tj == nil {
			return true
		}
		if ti == nil && tj != nil {
			return false
		}
		if ti != nil && tj != nil && !ti.Equal(*tj) {
			return ti.After(*tj)
		}
		return rows[i].RefID < rows[j].RefID
	})
	return rows
}

func RegistrationsAdminMerchPickup(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	id := requireConfStaff(w, r, ctx)
	if id == nil {
		return
	}
	conf, err := helpers.FindConf(r, ctx)
	if err != nil {
		handle404(w, r, ctx)
		return
	}
	itemID := strings.TrimSpace(mux.Vars(r)["itemID"])
	if err := getters.MarkShopOrderItemPickedUp(ctx, itemID, id.Email, "registration desk pickup"); err != nil {
		ctx.Err.Printf("/%s/admin/registrations/merch/%s/pickup: %s", conf.Tag, itemID, err)
		http.Redirect(w, r, fmt.Sprintf("/%s/admin/registrations?flash=%s", conf.Tag, url.QueryEscape("Could not mark merch pickup.")), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/%s/admin/registrations?flash=%s", conf.Tag, url.QueryEscape("Merch pickup marked complete.")), http.StatusSeeOther)
}

func RegistrationsAdminBulkEmail(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	if id := requireConfAdmin(w, r, ctx); id == nil {
		return
	}

	conf, err := helpers.FindConf(r, ctx)
	if err != nil {
		handle404(w, r, ctx)
		return
	}

	limitRequestBody(w, r, maxFormBodyBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	selectedEmails := r.Form["reg_emails"]

	title := r.FormValue("title")
	body := r.FormValue("body")
	if title == "" || body == "" {
		http.Redirect(w, r, fmt.Sprintf("/%s/admin/registrations?flash=Title+and+body+required", conf.Tag), http.StatusSeeOther)
		return
	}

	testEmail := r.FormValue("test_email")
	isTest := r.FormValue("send_test") == "1" && testEmail != ""
	saveOnSub := r.FormValue("save_onsub") == "1" && !isTest
	if saveOnSub {
		if strings.Contains(title, "{{") || strings.Contains(body, "{{") {
			http.Redirect(w, r, fmt.Sprintf("/%s/admin/registrations?flash=%s", conf.Tag,
				url.QueryEscape("Saved on-registration emails must use static copy without template fields.")), http.StatusSeeOther)
			return
		}
		expiry, parseErr := conferenceOnSubExpiry(r.FormValue("onsub_expiry"), conf)
		if parseErr != nil {
			http.Redirect(w, r, fmt.Sprintf("/%s/admin/registrations?flash=%s", conf.Tag,
				url.QueryEscape("Invalid on-registration expiry date.")), http.StatusSeeOther)
			return
		}
		if err := ensureConferenceRegistrationSubscribers(ctx, conf); err != nil {
			ctx.Err.Printf("/%s attendee onsub subscription reconciliation failed: %s", conf.Tag, err)
			http.Error(w, "Unable to prepare event audience", http.StatusInternalServerError)
			return
		}
		letter, createErr := getters.CreateTemplatedMissive(ctx, getters.MissiveInput{
			Title: title, Markdown: body, SendAt: "onsub", Newsletters: []string{conf.Tag},
			Expiry: expiry, ConferenceID: conf.Ref,
		})
		if createErr != nil {
			ctx.Err.Printf("/%s attendee onsub create failed: %s", conf.Tag, createErr)
			http.Error(w, "Unable to save event missive", http.StatusInternalServerError)
			return
		}
		if _, started, queueErr := missives.QueueMissiveByUID(ctx, letter.UID); queueErr != nil {
			ctx.Err.Printf("/%s attendee onsub queue failed: %s", conf.Tag, queueErr)
			http.Error(w, "Missive saved but could not be queued", http.StatusInternalServerError)
			return
		} else if !started {
			ctx.Err.Printf("/%s attendee onsub MISS-%d was already being scheduled", conf.Tag, letter.UID)
		}
		flash := fmt.Sprintf("MISS-%d is sending now and will be sent to new %s registrants until expiry", letter.UID, conf.Tag)
		http.Redirect(w, r, fmt.Sprintf("/%s/admin/registrations?flash=%s", conf.Tag, url.QueryEscape(flash)), http.StatusSeeOther)
		return
	}

	if len(selectedEmails) == 0 && !isTest {
		http.Redirect(w, r, fmt.Sprintf("/%s/admin/registrations?flash=No+attendees+selected", conf.Tag), http.StatusSeeOther)
		return
	}

	// Load registrations
	regs, err := getters.FetchRegistrations(ctx, conf.Ref)
	if err != nil {
		http.Error(w, "Unable to load registrations", http.StatusInternalServerError)
		return
	}

	if isTest {
		// Use first available registration as sample data
		var testReg *types.Registration
		if len(selectedEmails) > 0 {
			for _, reg := range regs {
				if reg.Email == selectedEmails[0] {
					testReg = reg
					break
				}
			}
		}
		if testReg == nil && len(regs) > 0 {
			testReg = regs[0]
		}
		if testReg == nil {
			http.Redirect(w, r, fmt.Sprintf("/%s/admin/registrations?flash=No+registrations+available", conf.Tag), http.StatusSeeOther)
			return
		}
		tr := *testReg
		tr.Email = testEmail
		_, err := emails.SendCustomToAttendee(ctx, &tr, conf, title, body)
		if err != nil {
			ctx.Err.Printf("/%s/admin/registrations/email test failed: %s", conf.Tag, err)
			http.Redirect(w, r, fmt.Sprintf("/%s/admin/registrations?flash=Test+email+failed", conf.Tag), http.StatusSeeOther)
			return
		}
		http.Redirect(w, r, fmt.Sprintf("/%s/admin/registrations?flash=Test+sent+to+%s", conf.Tag, testEmail), http.StatusSeeOther)
		return
	}

	emailSet := make(map[string]bool, len(selectedEmails))
	for _, e := range selectedEmails {
		emailSet[e] = true
	}

	// Deduplicate registrations by email for sending
	sent := 0
	sentEmails := make(map[string]bool)
	for _, reg := range regs {
		if !emailSet[reg.Email] || sentEmails[reg.Email] {
			continue
		}
		sentEmails[reg.Email] = true
		_, err := emails.SendCustomToAttendee(ctx, reg, conf, title, body)
		if err != nil {
			ctx.Err.Printf("/%s/admin/registrations/email -> %s failed: %s", conf.Tag, reg.Email, err)
			continue
		}
		sent++
	}

	flash := fmt.Sprintf("Sent+to+%d+of+%d+attendees", sent, len(selectedEmails))
	http.Redirect(w, r, fmt.Sprintf("/%s/admin/registrations?flash=%s", conf.Tag, flash), http.StatusSeeOther)
}

func conferenceOnSubExpiry(raw string, conf *types.Conf) (*time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		if conf == nil || conf.EndDate.IsZero() {
			return nil, nil
		}
		expiry := conf.EndDate
		return &expiry, nil
	}
	parsed, err := time.ParseInLocation("2006-01-02", raw, conf.Loc())
	if err != nil {
		return nil, err
	}
	expiry := time.Date(parsed.Year(), parsed.Month(), parsed.Day(), 23, 59, 59, 0, conf.Loc())
	return &expiry, nil
}

func ensureConferenceRegistrationSubscribers(ctx *config.AppContext, conf *types.Conf) error {
	registrations, err := getters.FetchRegistrations(ctx, conf.Ref)
	if err != nil {
		return err
	}
	seen := make(map[string]bool)
	for _, registration := range registrations {
		if registration == nil || registration.Revoked {
			continue
		}
		email := strings.ToLower(strings.TrimSpace(registration.Email))
		if email == "" || seen[email] {
			continue
		}
		seen[email] = true
		if _, err := getters.SubscribeEmailList(ctx, email, []string{conf.Tag}); err != nil {
			return err
		}
	}
	return nil
}

func RegistrationsAdminBulkCheckIn(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	if id := requireConfAdmin(w, r, ctx); id == nil {
		return
	}

	conf, err := helpers.FindConf(r, ctx)
	if err != nil {
		handle404(w, r, ctx)
		return
	}

	limitRequestBody(w, r, maxFormBodyBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	selectedEmails := r.Form["reg_emails"]
	if len(selectedEmails) == 0 {
		http.Redirect(w, r, fmt.Sprintf("/%s/admin/registrations?flash=No+attendees+selected", conf.Tag), http.StatusSeeOther)
		return
	}

	count, err := getters.BulkCheckInRegistrations(ctx, conf.Ref, selectedEmails)
	if err != nil {
		ctx.Err.Printf("/%s/admin/registrations/check-in failed: %s", conf.Tag, err)
		http.Redirect(w, r, fmt.Sprintf("/%s/admin/registrations?flash=Check-in+failed", conf.Tag), http.StatusSeeOther)
		return
	}
	flash := url.QueryEscape(fmt.Sprintf("Marked %d attendee(s) checked in", count))
	http.Redirect(w, r, fmt.Sprintf("/%s/admin/registrations?flash=%s", conf.Tag, flash), http.StatusSeeOther)
}

func ProposalAdmin(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	if id := requireConfAdmin(w, r, ctx); id == nil {
		return
	}

	conf, err := helpers.FindConf(r, ctx)
	if err != nil {
		handle404(w, r, ctx)
		return
	}

	rows, err := loadProposalRowsForConf(ctx, conf)
	if err != nil {
		http.Error(w, "Unable to load applicants", http.StatusInternalServerError)
		ctx.Err.Printf("/%s/admin/applicants failed: %s", conf.Tag, err.Error())
		return
	}

	sort.SliceStable(rows, func(i, j int) bool {
		return speakerName(rows[i].Speaker) < speakerName(rows[j].Speaker)
	})

	err = ctx.TemplateCache.ExecuteTemplate(w, "talks/applicants.tmpl", &ProposalAdminPage{
		Conf:         conf,
		Rows:         rows,
		FlashMessage: r.URL.Query().Get("flash"),
		Year:         helpers.CurrentYear(),
		EmailCompose: &EmailComposeData{
			Title:            "Email Selected Applicants",
			Description:      "Write a one-off email to speaker applicants. Uses Go template syntax.",
			TitlePlaceholder: "Subject line",
			BodyPlaceholder:  "Hi {{ .Speaker.Name }},\n\nThank you for applying to speak at {{ .Conf.Desc }}...",
			Fields: []EmailFieldGroup{
				fieldGroup(".Speaker", types.Speaker{}, false),
				fieldGroup(".Proposal", types.Proposal{}, false),
				fieldGroup(".Conf", types.Conf{}, false),
			},
		},
	})
	if err != nil {
		http.Error(w, "Unable to load page", http.StatusInternalServerError)
		ctx.Err.Printf("/%s/admin/applicants template failed: %s", conf.Tag, err.Error())
	}
}

// loadProposalRowsForConf returns one ProposalAdminRow per Proposal
// whose ScheduleFor matches conf, joined to the Speakers that filed
// it via the SpeakerProposal link table and to the ConfTalk (when
// scheduled). Rows whose proposal has no SpeakerProposal still
// appear with Speakers == nil.
//
// Each row carries pre-computed display labels (StartLabel,
// VenueLabel, …) and a CalState flag derived from the stored
// CalNotif vs the freshly-computed content hash. CalState drives
// the per-card "Send / Resend / Update cal invite" button.
func loadProposalRowsForConf(ctx *config.AppContext, conf *types.Conf) ([]*ProposalAdminRow, error) {
	proposals, err := getters.ListProposalsForConf(ctx, conf.Ref)
	if err != nil {
		return nil, fmt.Errorf("list proposals: %w", err)
	}

	proposalMap := make(map[string]*types.Proposal, len(proposals))
	for _, p := range proposals {
		if p != nil {
			proposalMap[p.ID] = p
		}
	}
	if len(proposalMap) == 0 {
		return nil, nil
	}

	speakers, err := getters.ListSpeakers(ctx)
	if err != nil {
		return nil, fmt.Errorf("list speakers: %w", err)
	}
	speakerMap := make(map[string]*types.Speaker, len(speakers))
	for _, sp := range speakers {
		speakerMap[sp.ID] = sp
	}

	sps, err := getters.ListSpeakerConfs(ctx, speakerMap, proposalMap)
	if err != nil {
		return nil, fmt.Errorf("list speaker confs: %w", err)
	}

	// Each SpeakerConf carries one or more Proposals (multi-relation `talk`).
	// Build proposalID → []*Speaker so each card can list all collaborators.
	speakersByProposal := make(map[string][]*types.Speaker, len(proposalMap))
	for _, sp := range sps {
		if sp.Speaker == nil {
			continue
		}
		for _, p := range sp.Proposals {
			if p == nil {
				continue
			}
			speakersByProposal[p.ID] = append(speakersByProposal[p.ID], sp.Speaker)
		}
	}

	loc := conf.Loc()
	confTalks, err := getters.ListConfTalksForConf(ctx, conf.Ref, proposalMap)
	if err != nil {
		return nil, fmt.Errorf("list conference talks: %w", err)
	}
	confTalkByProposal := make(map[string]*types.ConfTalk, len(confTalks))
	for _, ct := range confTalks {
		if ct == nil || ct.Conf == nil || ct.Conf.Ref != conf.Ref || ct.Proposal == nil {
			continue
		}
		confTalkByProposal[ct.Proposal.ID] = ct
	}
	rows := make([]*ProposalAdminRow, 0, len(proposalMap))
	for _, p := range proposalMap {
		spList := speakersByProposal[p.ID]
		// Stable order so the "first speaker" picked for the
		// email-compose .Speaker field is deterministic.
		sort.SliceStable(spList, func(i, j int) bool {
			return strings.ToLower(spList[i].Name) < strings.ToLower(spList[j].Name)
		})
		row := &ProposalAdminRow{
			Proposal:           p,
			Speakers:           spList,
			DurationDesiredMin: p.DesiredDuration,
		}
		if len(spList) > 0 {
			row.Speaker = spList[0]
		}

		// Pull the ConfTalk if this proposal has been scheduled.
		// Nil means the proposal isn't in the schedule yet.
		ct := confTalkByProposal[p.ID]
		if ct != nil {
			row.ConfTalk = ct
			row.TalkCardURL = TalkCardURL(ctx, conf.Tag, "1080p", ct.ID)
			if ct.Sched != nil {
				row.StartLabel = ct.Sched.Start.In(loc).Format("Mon Jan 2 · 3:04 PM")
				if ct.Sched.End != nil {
					row.EndLabel = ct.Sched.End.In(loc).Format("3:04 PM")
					row.DurationActualMin = int(ct.Sched.End.Sub(ct.Sched.Start).Minutes())
				}
			}
			row.VenueLabel = ics.MapVenue(ct.Venue)
			row.CalState = computeCalState(ct, p, conf)
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// computeCalState classifies a ConfTalk's CalNotif against its
// current content for the per-card cal-invite button. Returns one of
// "none" (no CalNotif yet), "fresh" (CalNotif matches current data —
// idempotent re-send), or "stale" (data changed since last send,
// re-send will bump SEQUENCE).
func computeCalState(ct *types.ConfTalk, p *types.Proposal, conf *types.Conf) string {
	if ct == nil || ct.Sched == nil || ct.Sched.End == nil {
		return ""
	}
	prev, ok := ics.ParseCalNotif(ct.CalNotif)
	if !ok || prev.HashHex == "" {
		return "none"
	}
	cur := ics.ContentHash(ct.Sched.Start, *ct.Sched.End, conf.Tag, p.Title)
	if cur == prev.HashHex {
		return "fresh"
	}
	return "stale"
}

func AdminProposalRefreshCard(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	if id := requireConfAdmin(w, r, ctx); id == nil {
		return
	}
	if !ctx.InProduction {
		http.Redirect(w, r, fmt.Sprintf("/%s/admin/applicants?flash=%s", mux.Vars(r)["conf"], url.QueryEscape("Social card updates are disabled outside production.")), http.StatusSeeOther)
		return
	}
	conf, err := helpers.FindConf(r, ctx)
	if err != nil {
		handle404(w, r, ctx)
		return
	}
	proposalID := strings.TrimSpace(mux.Vars(r)["proposalID"])
	talk, err := talkForProposalMediaRefresh(ctx, conf, proposalID)
	if err != nil {
		ctx.Err.Printf("/%s/admin/applicants/%s/refresh-card: %s", conf.Tag, proposalID, err)
		http.Redirect(w, r, fmt.Sprintf("/%s/admin/applicants?flash=%s", conf.Tag, url.QueryEscape("Refresh failed: "+err.Error())), http.StatusSeeOther)
		return
	}
	go RefreshTalkCardsForceOpt(ctx, []*types.Talk{talk}, true)
	http.Redirect(w, r, fmt.Sprintf("/%s/admin/applicants?flash=%s", conf.Tag, url.QueryEscape("Queued card refresh for "+talk.Name)), http.StatusSeeOther)
}

func talkForProposalMediaRefresh(ctx *config.AppContext, conf *types.Conf, proposalID string) (*types.Talk, error) {
	if proposalID == "" {
		return nil, fmt.Errorf("missing proposal")
	}
	proposals, err := getters.ListProposals(ctx)
	if err != nil {
		return nil, fmt.Errorf("list proposals: %w", err)
	}
	proposalMap := make(map[string]*types.Proposal, len(proposals))
	for _, p := range proposals {
		if p != nil {
			proposalMap[p.ID] = p
		}
	}
	proposal := proposalMap[proposalID]
	if proposal == nil {
		return nil, fmt.Errorf("proposal not found")
	}
	if proposal.ScheduleFor == nil || proposal.ScheduleFor.Ref != conf.Ref {
		return nil, fmt.Errorf("proposal is not attached to %s", conf.Tag)
	}
	confTalks, err := getters.ListConfTalks(ctx, proposalMap)
	if err != nil {
		return nil, fmt.Errorf("list conf talks: %w", err)
	}
	var target *types.ConfTalk
	for _, ct := range confTalks {
		if ct != nil && ct.Proposal != nil && ct.Proposal.ID == proposalID {
			target = ct
			break
		}
	}
	if target == nil {
		return nil, fmt.Errorf("proposal is not scheduled yet")
	}
	talks, err := getters.LoadTalksFromConfTalks(ctx, conf.Tag)
	if err != nil {
		return nil, fmt.Errorf("load talks: %w", err)
	}
	for _, talk := range talks {
		if talk != nil && talk.ID == target.ID {
			return talk, nil
		}
	}
	return nil, fmt.Errorf("scheduled talk card source not found")
}

func talksForSpeakerMediaRefresh(ctx *config.AppContext, conf *types.Conf, speakerID string) ([]*types.Talk, error) {
	var out []*types.Talk
	for _, p := range loadConfProposals(ctx, conf) {
		if p == nil {
			continue
		}
		var matched bool
		for _, sc := range resolveProposalSpeakers(p, ctx) {
			if sc != nil && sc.Speaker != nil && sc.Speaker.ID == speakerID {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		ct, err := getters.GetConfTalkByProposal(ctx, p.ID)
		if err != nil {
			return nil, fmt.Errorf("lookup conftalk for proposal %s: %w", p.ID, err)
		}
		if ct == nil {
			continue
		}
		out = append(out, talkForAdminMediaRefresh(ctx, conf, p, ct))
	}
	return out, nil
}

func talkForAdminMediaRefresh(ctx *config.AppContext, conf *types.Conf, proposal *types.Proposal, ct *types.ConfTalk) *types.Talk {
	talk := &types.Talk{
		ID:          ct.ID,
		Name:        proposal.Title,
		Description: proposal.Description,
		Type:        proposal.TalkType,
		Status:      proposal.Status,
		Event:       conf.Tag,
		Clipart:     ct.Clipart,
		Sched:       ct.Sched,
		Venue:       ct.Venue,
		Section:     ct.Section,
		CalNotif:    ct.CalNotif,
		TalkCardURL: ct.SocialCard,
	}
	if talk.Sched != nil {
		talk.TimeDesc = talk.Sched.Desc()
	}
	for _, sc := range resolveProposalSpeakers(proposal, ctx) {
		if sc == nil || sc.Speaker == nil {
			continue
		}
		view := *sc.Speaker
		if sc.Company != "" {
			view.Company = sc.Company
		}
		if sc.OrgPhoto != "" {
			view.OrgLogo = sc.OrgPhoto
		}
		talk.Speakers = append(talk.Speakers, &view)
	}
	return talk
}

func speakerName(sp *types.Speaker) string {
	if sp == nil {
		return ""
	}
	return sp.Name
}

// AdminProposalSendCalAll fires cal invites for every scheduled
// proposal on the page where the data hasn't drifted since the
// last send (CalState in {none, fresh}; "stale" is skipped). The
// "none" rows produce first-send emails (seq=0). "fresh" rows hit
// the hash-unchanged short-circuit inside dispatch and don't email
// anyone. "stale" is deliberately excluded so an admin reviews
// pending changes individually via the per-card "Update cal
// invite" button.
//
// Path: POST /{conf}/admin/applicants/sendcal-all
func AdminProposalSendCalAll(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	if id := requireConfAdmin(w, r, ctx); id == nil {
		return
	}
	conf, err := helpers.FindConf(r, ctx)
	if err != nil {
		handle404(w, r, ctx)
		return
	}

	rows, err := loadProposalRowsForConf(ctx, conf)
	if err != nil {
		ctx.Err.Printf("/%s/admin/applicants/sendcal-all load rows: %s", conf.Tag, err)
		http.Redirect(w, r,
			fmt.Sprintf("/%s/admin/applicants?flash=%s",
				conf.Tag, url.QueryEscape("Bulk sendcal failed: "+err.Error())),
			http.StatusSeeOther)
		return
	}

	var attempted, sent, skippedStale, failed int
	for _, row := range rows {
		if row == nil || row.Proposal == nil {
			continue
		}
		// Skip unscheduled proposals — no ConfTalk → no
		// CalState → no cal-invite to send.
		if row.CalState == "" {
			continue
		}
		// Skip stale: data has drifted since the last send,
		// the admin should review and click "Update cal
		// invite" individually rather than push a silent
		// SEQUENCE bump out via the bulk button.
		if row.CalState == "stale" {
			skippedStale++
			continue
		}
		attempted++
		// force=false: "fresh" rows hit the hash-unchanged
		// no-op inside dispatch and don't email; "none" rows
		// fire seq=0 first-sends.
		if err := DispatchTalkICSForProposal(ctx, row.Proposal, conf, row.Speakers, false); err != nil {
			ctx.Err.Printf("sendcal-all %q: %s", row.Proposal.Title, err)
			failed++
			continue
		}
		// "fresh" returns nil from dispatch but didn't actually
		// email; only count "none" as a real send. We can tell
		// them apart by the entering CalState.
		if row.CalState == "none" {
			sent++
			// First-send locks the schedule in: flip
			// Accepted → Scheduled.
			if row.Proposal.Status == StatusAccepted {
				if err := getters.UpdateProposalStatus(ctx, row.Proposal.ID, StatusScheduled); err != nil {
					ctx.Err.Printf("sendcal-all %q status flip: %s", row.Proposal.Title, err)
				}
			}
		}
	}

	flash := fmt.Sprintf("Bulk cal invites: %d sent · %d already current · %d pending updates skipped",
		sent, attempted-sent-failed, skippedStale)
	if failed > 0 {
		flash = fmt.Sprintf("%s · %d failed (see logs)", flash, failed)
	}
	http.Redirect(w, r,
		fmt.Sprintf("/%s/admin/applicants?flash=%s",
			conf.Tag, url.QueryEscape(flash)),
		http.StatusSeeOther)
}

// AdminProposalSendCal handles the per-card "Send / Resend /
// Update cal invite" button on /{conf}/admin/applicants. Looks up
// the proposal's ConfTalk + speakers and fires
// DispatchTalkICSForProposal. force=true is implied — clicking the
// button means the admin wants a send regardless of whether the
// content hash changed (the button label tells the admin which
// state they're in; the backend always honors the click).
//
// Path: POST /{conf}/admin/proposals/{proposalID}/sendcal
func AdminProposalSendCal(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	if id := requireConfAdmin(w, r, ctx); id == nil {
		return
	}
	conf, err := helpers.FindConf(r, ctx)
	if err != nil {
		handle404(w, r, ctx)
		return
	}
	proposalID := mux.Vars(r)["proposalID"]
	if proposalID == "" {
		http.Redirect(w, r,
			fmt.Sprintf("/%s/admin/applicants?flash=Missing+proposal", conf.Tag),
			http.StatusSeeOther)
		return
	}

	proposal, err := getters.GetProposal(ctx, proposalID)
	if err != nil || proposal == nil {
		http.Redirect(w, r,
			fmt.Sprintf("/%s/admin/applicants?flash=Proposal+not+found", conf.Tag),
			http.StatusSeeOther)
		return
	}

	speakers, err := proposalSpeakers(ctx, proposal)
	if err != nil {
		ctx.Err.Printf("/%s/admin/proposals/%s/sendcal speakers: %s", conf.Tag, proposalID, err)
		http.Redirect(w, r,
			fmt.Sprintf("/%s/admin/applicants?flash=%s",
				conf.Tag, url.QueryEscape("Cal invite failed: "+err.Error())),
			http.StatusSeeOther)
		return
	}
	if err := DispatchTalkICSForProposal(ctx, proposal, conf, speakers, true); err != nil {
		ctx.Err.Printf("/%s/admin/proposals/%s/sendcal: %s", conf.Tag, proposalID, err)
		http.Redirect(w, r,
			fmt.Sprintf("/%s/admin/applicants?flash=%s",
				conf.Tag, url.QueryEscape("Cal invite failed: "+err.Error())),
			http.StatusSeeOther)
		return
	}

	// Sending the cal invite is what locks the talk in: flip
	// Accepted (draft) → Scheduled. Re-sends and updates leave
	// the status alone (already Scheduled). Best-effort — the
	// dispatch already succeeded, so log the status-write
	// failure but still tell the admin the invite went out.
	if proposal.Status == StatusAccepted {
		if err := getters.UpdateProposalStatus(ctx, proposalID, StatusScheduled); err != nil {
			ctx.Err.Printf("/%s/admin/proposals/%s/sendcal status flip: %s", conf.Tag, proposalID, err)
		}
	}

	http.Redirect(w, r,
		fmt.Sprintf("/%s/admin/applicants?flash=%s",
			conf.Tag,
			url.QueryEscape(fmt.Sprintf("Cal invite sent for %q to %d speaker(s).", proposal.Title, len(speakers)))),
		http.StatusSeeOther)
}

// proposalSpeakers walks proposal.SpeakerConfRefs and returns the *Speaker for
// each. Used by per-proposal cal-invite dispatch where the page-level speakers
// map isn't already in scope. Distinct from resolveProposalSpeakers
// (admin_review.go), which returns SpeakerConf wrappers.
func proposalSpeakers(ctx *config.AppContext, proposal *types.Proposal) ([]*types.Speaker, error) {
	if proposal == nil {
		return nil, nil
	}
	out := make([]*types.Speaker, 0, len(proposal.SpeakerConfRefs))
	for _, ref := range proposal.SpeakerConfRefs {
		sc, err := getters.GetSpeakerConfByID(ctx, ref)
		if err != nil {
			return nil, fmt.Errorf("speaker conf %s: %w", ref, err)
		}
		if sc == nil || sc.Speaker == nil {
			continue
		}
		out = append(out, sc.Speaker)
	}
	return out, nil
}

func ProposalAdminBulkEmail(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	if id := requireConfAdmin(w, r, ctx); id == nil {
		return
	}

	conf, err := helpers.FindConf(r, ctx)
	if err != nil {
		handle404(w, r, ctx)
		return
	}

	limitRequestBody(w, r, maxFormBodyBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	proposalRefs := r.Form["proposal_refs"]
	if len(proposalRefs) == 0 {
		http.Redirect(w, r, fmt.Sprintf("/%s/admin/applicants?flash=No+applicants+selected", conf.Tag), http.StatusSeeOther)
		return
	}

	title := r.FormValue("title")
	body := r.FormValue("body")
	if title == "" || body == "" {
		http.Redirect(w, r, fmt.Sprintf("/%s/admin/applicants?flash=Title+and+body+required", conf.Tag), http.StatusSeeOther)
		return
	}

	rows, err := loadProposalRowsForConf(ctx, conf)
	if err != nil {
		http.Error(w, "Unable to load applicants", http.StatusInternalServerError)
		ctx.Err.Printf("/%s/admin/applicants/email failed: %s", conf.Tag, err.Error())
		return
	}

	rowByID := make(map[string]*ProposalAdminRow, len(rows))
	for _, row := range rows {
		rowByID[row.Proposal.ID] = row
	}

	refSet := make(map[string]bool, len(proposalRefs))
	for _, ref := range proposalRefs {
		refSet[ref] = true
	}

	testEmail := r.FormValue("test_email")
	isTest := r.FormValue("send_test") == "1" && testEmail != ""

	if isTest {
		for _, ref := range proposalRefs {
			row := rowByID[ref]
			if row == nil || row.Speaker == nil {
				continue
			}
			testSpeaker := *row.Speaker
			testSpeaker.Email = testEmail
			_, err := emails.SendCustomToProposalSpeaker(ctx, row.Proposal, &testSpeaker, conf, title, body)
			if err != nil {
				http.Redirect(w, r, fmt.Sprintf("/%s/admin/applicants?flash=Test+email+failed:+%s", conf.Tag, err.Error()), http.StatusSeeOther)
				return
			}
			http.Redirect(w, r, fmt.Sprintf("/%s/admin/applicants?flash=Test+sent+to+%s", conf.Tag, testEmail), http.StatusSeeOther)
			return
		}
		http.Redirect(w, r, fmt.Sprintf("/%s/admin/applicants?flash=No+applicant+selected+for+test", conf.Tag), http.StatusSeeOther)
		return
	}

	sent := 0
	for _, ref := range proposalRefs {
		row := rowByID[ref]
		if row == nil || row.Speaker == nil || row.Speaker.Email == "" {
			continue
		}
		_, err := emails.SendCustomToProposalSpeaker(ctx, row.Proposal, row.Speaker, conf, title, body)
		if err != nil {
			ctx.Err.Printf("/%s/admin/applicants/email -> %s failed: %s", conf.Tag, row.Speaker.Email, err)
			continue
		}
		sent++
	}

	flash := fmt.Sprintf("Sent+to+%d+of+%d+applicants", sent, len(proposalRefs))
	http.Redirect(w, r, fmt.Sprintf("/%s/admin/applicants?flash=%s", conf.Tag, flash), http.StatusSeeOther)
}

// ProposalAdminAccept flips a Proposal to Accepted and creates a ConfTalk row.
// Always redirects back to the applicants page with a flash describing the
// outcome.
func ProposalAdminAccept(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	if id := requireConfAdmin(w, r, ctx); id == nil {
		return
	}

	conf, err := helpers.FindConf(r, ctx)
	if err != nil {
		handle404(w, r, ctx)
		return
	}

	limitRequestBody(w, r, maxFormBodyBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	proposalID := r.FormValue("proposal_ref")
	if proposalID == "" {
		http.Redirect(w, r, fmt.Sprintf("/%s/admin/applicants?flash=No+proposal+selected", conf.Tag), http.StatusSeeOther)
		return
	}

	result, err := newAcceptPipeline(ctx).AcceptProposal(proposalID)
	if err != nil {
		ctx.Err.Printf("/%s/admin/applicants/accept (%s) failed: %s", conf.Tag, proposalID, err)
		flash := url.QueryEscape(fmt.Sprintf("Accept failed: %s", err.Error()))
		http.Redirect(w, r, fmt.Sprintf("/%s/admin/applicants?flash=%s", conf.Tag, flash), http.StatusSeeOther)
		return
	}

	var msg string
	if result.AlreadyAccepted {
		msg = "Already accepted"
	} else {
		msg = "Accepted: created conf talk"
	}
	http.Redirect(w, r, fmt.Sprintf("/%s/admin/applicants?flash=%s", conf.Tag, url.QueryEscape(msg)), http.StatusSeeOther)
}

// SendVolCals fans the self-hosted ICS pipeline across every
// SendVolOrientation broadcasts the volunteer-orientation invite
// to every Scheduled volunteer for a conf. Used by the
// "Resend orientation invite" button on /{conf}/volcoord when the
// orientation time has changed and the admin wants the new time
// to land in every volunteer's calendar in one click.
//
// Unlike the per-vol DispatchOrientICS (fires from scheduledFlow,
// hash-gated), this is an explicit force-send: SEQUENCE bumps
// once and the same seq lands on every recipient. Conf.OrientCalNotif
// stamps the new state.
//
// Path: POST /{conf}/volcoord/send-orientation
func SendVolOrientation(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	if id := requireConfVolcoord(w, r, ctx); id == nil {
		return
	}
	conf, err := helpers.FindConf(r, ctx)
	if err != nil {
		handle404(w, r, ctx)
		return
	}

	volinfo, err := getters.GetVolInfo(ctx, conf.Ref)
	if err != nil || volinfo == nil || volinfo.OrientTimes == nil || volinfo.OrientTimes.End == nil {
		http.Redirect(w, r,
			fmt.Sprintf("/%s/volcoord?flash=%s", conf.Tag,
				url.QueryEscape("No orientation time set — add it on the conf's VolInfo row first.")),
			http.StatusSeeOther)
		return
	}

	vols, err := getters.ListVolunteersForConf(ctx, conf.Ref)
	if err != nil {
		ctx.Err.Printf("/%s/volcoord/send-orientation list vols: %s", conf.Tag, err)
		http.Error(w, "Unable to load volunteers", http.StatusInternalServerError)
		return
	}

	recipients := make([]ics.Attendee, 0, len(vols))
	for _, v := range vols {
		if v == nil || v.Email == "" {
			continue
		}
		// Only Scheduled vols got an orientation invite the
		// first time around (DispatchOrientICS fires inside
		// scheduledFlow, post-status flip). Mirror that here
		// so the broadcast doesn't blast unscheduled
		// applicants who never received the original.
		if v.Status != "Scheduled" {
			continue
		}
		recipients = append(recipients, ics.Attendee{Email: v.Email, Name: v.Name})
	}

	recipients = append(recipients, orientationStaffRecipients(ctx, conf.Tag)...)
	recipients = dedupeAttendees(recipients)

	if len(recipients) == 0 {
		http.Redirect(w, r,
			fmt.Sprintf("/%s/volcoord?flash=%s", conf.Tag,
				url.QueryEscape("No Scheduled volunteers or staff/admin recipients to notify.")),
			http.StatusSeeOther)
		return
	}

	sent, err := BroadcastOrientICS(ctx, conf, volinfo.OrientTimes.Start, *volinfo.OrientTimes.End, volinfo.OrientLink, recipients)
	if err != nil {
		ctx.Err.Printf("/%s/volcoord/send-orientation: %s", conf.Tag, err)
		http.Redirect(w, r,
			fmt.Sprintf("/%s/volcoord?flash=%s", conf.Tag,
				url.QueryEscape("Orientation broadcast failed: "+err.Error())),
			http.StatusSeeOther)
		return
	}

	http.Redirect(w, r,
		fmt.Sprintf("/%s/volcoord?flash=%s", conf.Tag,
			url.QueryEscape(fmt.Sprintf("Orientation invite re-sent to %d recipient(s).", sent))),
		http.StatusSeeOther)
}

func VolAdminScheduleOrientation(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	if id := requireConfVolcoord(w, r, ctx); id == nil {
		return
	}
	conf, err := helpers.FindConf(r, ctx)
	if err != nil {
		handle404(w, r, ctx)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Redirect(w, r, fmt.Sprintf("/%s/volcoord?flash=%s", conf.Tag, url.QueryEscape("Bad orientation form.")), http.StatusSeeOther)
		return
	}
	start, err := parseOrientationTime(r.FormValue("start"), conf)
	if err != nil {
		http.Redirect(w, r, fmt.Sprintf("/%s/volcoord?flash=%s", conf.Tag, url.QueryEscape("Orientation start time is required.")), http.StatusSeeOther)
		return
	}
	end, err := parseOrientationTime(r.FormValue("end"), conf)
	if err != nil || !end.After(start) {
		http.Redirect(w, r, fmt.Sprintf("/%s/volcoord?flash=%s", conf.Tag, url.QueryEscape("Orientation end time must be after the start time.")), http.StatusSeeOther)
		return
	}
	orientLink := strings.TrimSpace(r.FormValue("orient_link"))
	if orientLink == "" {
		http.Redirect(w, r, fmt.Sprintf("/%s/volcoord?flash=%s", conf.Tag, url.QueryEscape("Orientation link is required.")), http.StatusSeeOther)
		return
	}
	volinfo, err := getters.GetVolInfo(ctx, conf.Ref)
	if err != nil || volinfo == nil {
		ctx.Err.Printf("/%s/volcoord/orientation volinfo: %s", conf.Tag, err)
		http.Redirect(w, r, fmt.Sprintf("/%s/volcoord?flash=%s", conf.Tag, url.QueryEscape("No VolInfo row found for this conference.")), http.StatusSeeOther)
		return
	}
	if err := getters.UpdateVolInfoOrientation(ctx, volinfo.Ref, start, end, orientLink); err != nil {
		ctx.Err.Printf("/%s/volcoord/orientation update: %s", conf.Tag, err)
		http.Redirect(w, r, fmt.Sprintf("/%s/volcoord?flash=%s", conf.Tag, url.QueryEscape("Orientation update failed: "+err.Error())), http.StatusSeeOther)
		return
	}
	vols, err := getters.ListVolunteersForConf(ctx, conf.Ref)
	if err != nil {
		ctx.Err.Printf("/%s/volcoord/orientation list vols: %s", conf.Tag, err)
		http.Redirect(w, r, fmt.Sprintf("/%s/volcoord?flash=%s", conf.Tag, url.QueryEscape("Orientation saved, but volunteers could not be loaded.")), http.StatusSeeOther)
		return
	}
	recipients := dedupeAttendees(append(scheduledVolunteerAttendees(vols), orientationStaffRecipients(ctx, conf.Tag)...))
	if len(recipients) == 0 {
		http.Redirect(w, r, fmt.Sprintf("/%s/volcoord?flash=%s", conf.Tag, url.QueryEscape("Orientation saved. No Scheduled volunteers or staff/admin recipients to notify.")), http.StatusSeeOther)
		return
	}
	sent, err := BroadcastOrientICS(ctx, conf, start, end, orientLink, recipients)
	if err != nil {
		ctx.Err.Printf("/%s/volcoord/orientation broadcast: %s", conf.Tag, err)
		http.Redirect(w, r, fmt.Sprintf("/%s/volcoord?flash=%s", conf.Tag, url.QueryEscape("Orientation saved, but invite send failed: "+err.Error())), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/%s/volcoord?flash=%s", conf.Tag, url.QueryEscape(fmt.Sprintf("Orientation scheduled and invite sent to %d recipient(s).", sent))), http.StatusSeeOther)
}

func orientationInputValues(volinfo *types.VolInfo, conf *types.Conf) (string, string) {
	if volinfo == nil || volinfo.OrientTimes == nil {
		return "", ""
	}
	loc := time.Local
	if conf != nil {
		loc = conf.Loc()
	}
	start := volinfo.OrientTimes.Start.In(loc).Format("2006-01-02T15:04")
	end := ""
	if volinfo.OrientTimes.End != nil {
		end = volinfo.OrientTimes.End.In(loc).Format("2006-01-02T15:04")
	}
	return start, end
}

func parseOrientationTime(raw string, conf *types.Conf) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, fmt.Errorf("empty orientation time")
	}
	loc := time.Local
	if conf != nil {
		loc = conf.Loc()
	}
	return time.ParseInLocation("2006-01-02T15:04", raw, loc)
}

func scheduledVolunteerAttendees(vols []*types.Volunteer) []ics.Attendee {
	out := make([]ics.Attendee, 0, len(vols))
	for _, v := range vols {
		if v == nil || v.Email == "" || v.Status != "Scheduled" {
			continue
		}
		out = append(out, ics.Attendee{Email: v.Email, Name: v.Name})
	}
	return out
}

func orientationStaffRecipients(ctx *config.AppContext, confTag string) []ics.Attendee {
	speakers, err := getters.ListSpeakers(ctx)
	if err != nil || len(speakers) == 0 {
		return nil
	}
	out := make([]ics.Attendee, 0)
	for _, sp := range speakers {
		if sp == nil || sp.Email == "" || !speakerGetsOrientationStaffInvite(sp, confTag) {
			continue
		}
		out = append(out, ics.Attendee{Email: sp.Email, Name: sp.Name})
	}
	return out
}

func speakerGetsOrientationStaffInvite(sp *types.Speaker, confTag string) bool {
	for _, role := range auth.ParseRoles(sp.Roles) {
		if role.Scope != auth.GlobalScope && role.Scope != confTag {
			continue
		}
		switch role.Name {
		case auth.RoleAdmin, auth.RoleVolcoord, auth.RoleStaff:
			return true
		}
	}
	return false
}

func dedupeAttendees(in []ics.Attendee) []ics.Attendee {
	seen := map[string]bool{}
	out := make([]ics.Attendee, 0, len(in))
	for _, a := range in {
		email := strings.ToLower(strings.TrimSpace(a.Email))
		if email == "" || seen[email] {
			continue
		}
		seen[email] = true
		a.Email = strings.TrimSpace(a.Email)
		out = append(out, a)
	}
	return out
}

// scheduled volunteer shift for a conf. Mirrors SendCals on the
// volunteer side; per-shift CalNotif now stores the "UID:Sequence:
// Hashbytes" triple. Idempotent re-clicks skip emails when nothing
// changed.
func SendVolCals(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	conf, err := helpers.FindConf(r, ctx)
	if err != nil {
		handle404(w, r, ctx)
		return
	}

	shifts, err := getters.GetShiftsForConf(ctx, conf.Tag)
	if err != nil {
		ctx.Err.Printf("/%s/volcoord/sendcal failed to get shifts: %s", conf.Tag, err.Error())
		http.Error(w, "Unable to load shifts", http.StatusInternalServerError)
		return
	}

	vols, err := getters.ListVolunteersForConf(ctx, conf.Ref)
	if err != nil {
		ctx.Err.Printf("/%s/volcoord/sendcal failed to get volunteers: %s", conf.Tag, err.Error())
		http.Error(w, "Unable to load volunteers", http.StatusInternalServerError)
		return
	}

	// Build a map of volunteer ref -> attendee (email + name) so
	// the rendered ICS carries CN= alongside mailto:.
	volByRef := make(map[string]ics.Attendee)
	for _, vol := range vols {
		if vol == nil || vol.Email == "" || vol.Status != "Scheduled" {
			continue
		}
		volByRef[vol.Ref] = ics.Attendee{Email: vol.Email, Name: vol.Name}
	}

	failed := 0
	for _, shift := range shifts {
		if len(shift.AssigneesRef) == 0 {
			continue
		}
		if shift.ShiftTime == nil || shift.ShiftTime.End == nil {
			failed++
			ctx.Err.Printf("Skipping shift %s: no end time", shift.Name)
			continue
		}

		recipients := make([]ics.Attendee, 0, len(shift.AssigneesRef))
		for _, ref := range shift.AssigneesRef {
			if a, ok := volByRef[ref]; ok {
				recipients = append(recipients, a)
			}
		}
		if len(recipients) == 0 {
			continue
		}

		if err := DispatchShiftICS(ctx, shift, conf, recipients, kindRequest, true); err != nil {
			failed++
			ctx.Err.Printf("vol sendcal %q: %s", shift.Name, err)
		}
	}
	message := fmt.Sprintf("Shift calendar invite requests completed; %d shifts failed.", failed)
	http.Redirect(w, r, "/"+conf.Tag+"/volcoord?flash="+url.QueryEscape(message), http.StatusSeeOther)

}
