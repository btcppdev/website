package imgproc

import (
	"btcpp-web/static"
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html/template"
	"image/jpeg"
	"image/png"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/chromedp/chromedp"
)

// ShortID returns a 12-char hex content fingerprint (first 6 bytes of SHA-256).
// Same bytes always produce the same ID, so it doubles as a Spaces dedupe key:
// 48 bits of address space is plenty for our speaker photo volume.
func ShortID(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:6])
}

// SocialCardID fingerprints the product image, displayed name and price, and HTML template.
// Editing the template therefore produces a new object key instead of leaving
// social networks and CDNs pointed at a cached rendering of the old layout.
func SocialCardID(data []byte, productName, productPrice string) string {
	hash := sha256.New()
	hash.Write([]byte(socialCardTemplateSource))
	hash.Write([]byte{0})
	hash.Write(socialCardBrandFont)
	hash.Write([]byte{0})
	hash.Write(socialCardFrontierFont)
	hash.Write([]byte{0})
	hash.Write([]byte(strings.TrimSpace(productName)))
	hash.Write([]byte{0})
	hash.Write([]byte(strings.TrimSpace(productPrice)))
	hash.Write([]byte{0})
	hash.Write(data)
	return hex.EncodeToString(hash.Sum(nil)[:6])
}

const ffmpegTimeout = 60 * time.Second
const socialCardRenderTimeout = 60 * time.Second

const (
	SocialCardWidth  = 1200
	SocialCardHeight = 630
)

//go:embed merch_social_card.html
var socialCardTemplateSource string

//go:embed site_social_card.html
var siteSocialCardTemplateSource string

//go:embed ubuntu_bold_italic.ttf
var socialCardBrandFont []byte

//go:embed source_serif_4_italic.ttf
var socialCardFrontierFont []byte

var socialCardFrontierURL = template.URL("data:font/ttf;base64," + base64.StdEncoding.EncodeToString(socialCardFrontierFont))

//go:embed source_serif_4_regular.ttf
var socialCardProfileFont []byte

var socialCardProfileURL = template.URL("data:font/ttf;base64," + base64.StdEncoding.EncodeToString(socialCardProfileFont))

//go:embed permanent_marker.ttf
var socialCardChalkFont []byte

//go:embed ibm_plex_sans.ttf
var socialCardPlexSansFont []byte

//go:embed ibm_plex_mono_regular.ttf
var socialCardPlexMonoFont []byte

//go:embed ibm_plex_mono_bold.ttf
var socialCardPlexMonoBoldFont []byte

var socialCardPlexSansURL = template.URL("data:font/ttf;base64," + base64.StdEncoding.EncodeToString(socialCardPlexSansFont))
var socialCardPlexMonoURL = template.URL("data:font/ttf;base64," + base64.StdEncoding.EncodeToString(socialCardPlexMonoFont))
var socialCardPlexMonoBoldURL = template.URL("data:font/ttf;base64," + base64.StdEncoding.EncodeToString(socialCardPlexMonoBoldFont))
var socialCardArchivoURL = template.URL("data:font/ttf;base64," + base64.StdEncoding.EncodeToString(static.ArchivoFont))

var socialCardTemplate = template.Must(template.New("merch_social_card.html").Parse(socialCardTemplateSource))
var siteSocialCardTemplate = template.Must(template.New("site_social_card.html").Parse(siteSocialCardTemplateSource))

var socialCardChromeSlots = make(chan struct{}, 2)

type socialCardTemplateData struct {
	ProductImageURL template.URL
	ProductName     string
	ProductPrice    string
	BrandFontURL    template.URL
	FrontierFontURL template.URL
}

type SiteSocialCardStat struct {
	Value string
	Label string
}

type SiteSocialCardMapPoint struct {
	X        float64
	Y        float64
	Upcoming bool
}

type SiteSocialCardMember struct {
	Name  string
	Photo string
}

// SiteSocialCard describes the shared large-image unfurl used by public site
// landing pages. Images must be public HTTP(S) URLs or site-relative paths when
// RenderSiteSocialCardHTML is used for an in-browser preview.
type SiteSocialCard struct {
	Kind           string
	Eyebrow        string
	Title          string
	TitleSuffix    string
	Subtitle       string
	Location       string
	EventEdition   string
	EventDate      string
	Footer         string
	AccentColor    string
	TextColor      string
	ValueLabel     string
	Value          string
	ValueSuffix    string
	FundingGoal    string
	FundingPercent int64
	Callout        string
	HeroImage      string
	SponsorLabel   string
	SponsorLogos   []string
	SponsorNames   []string
	PoweredByLogos []string
	PoweredByNames []string
	Images         []string
	ImageSublabels []string
	ImageLabels    []string
	Team           []SiteSocialCardMember
	Details        []string
	Badges         []string
	AwardRibbon    int // 1–3 for podium placement; 4 for an honorable mention.
	Stats          []SiteSocialCardStat
	MapImage       string
	MapPoints      []SiteSocialCardMapPoint
	ProfileHandle  string
	XHandle        string
	GitHubHandle   string
}

type siteSocialCardTemplateImage struct {
	URL      template.URL
	Label    string
	Sublabel string
}

type siteSocialCardTemplateMapPoint struct {
	Style    template.CSS
	Upcoming bool
}

type siteSocialCardTemplateMember struct {
	Name     string
	Photo    template.URL
	Initials string
}

type siteSocialCardTemplateData struct {
	SiteSocialCard
	BrandFontURL           template.URL
	FrontierFontURL        template.URL
	ProfileFontURL         template.URL
	ChalkFontURL           template.URL
	ProjectSansFontURL     template.URL
	ProjectMonoFontURL     template.URL
	ProjectMonoBoldFontURL template.URL
	EditorialSansFontURL   template.URL
	CardHeroImage          template.URL
	CardSponsors           []siteSocialCardTemplateImage
	CardPoweredBy          []siteSocialCardTemplateImage
	CardImages             []siteSocialCardTemplateImage
	CardTeam               []siteSocialCardTemplateMember
	TeamOverflow           int
	CardMapImage           template.URL
	CardMapPoints          []siteSocialCardTemplateMapPoint
	CardStyle              template.CSS
	AwardValueWhole        string
	AwardValueDecimal      string
	AwardValueUnit         string
}

// SiteSocialCardID fingerprints the editable template, logo, and public page
// data. It is used as the metadata URL version so social-network caches refresh
// when either the content or the design changes.
func SiteSocialCardID(card SiteSocialCard) string {
	hash := sha256.New()
	hash.Write([]byte(siteSocialCardTemplateSource))
	hash.Write([]byte{0})
	hash.Write(socialCardBrandFont)
	hash.Write([]byte{0})
	hash.Write(socialCardFrontierFont)
	hash.Write([]byte{0})
	hash.Write(socialCardChalkFont)
	if card.Kind == "person" || card.Kind == "whois" {
		hash.Write([]byte{0})
		hash.Write(socialCardProfileFont)
	}
	if card.Kind == "conference" || card.Kind == "passes" {
		hash.Write([]byte{0})
		hash.Write(static.ArchivoFont)
	}
	if card.Kind == "project" || card.Kind == "award-winner" || card.Kind == "contact" || card.Kind == "api" {
		for _, font := range [][]byte{socialCardPlexSansFont, socialCardPlexMonoFont, socialCardPlexMonoBoldFont} {
			hash.Write([]byte{0})
			hash.Write(font)
		}
	}
	cardJSON, err := json.Marshal(card)
	if err != nil {
		panic(fmt.Sprintf("fingerprint site social card: %s", err))
	}
	hash.Write([]byte{0})
	hash.Write(cardJSON)
	return hex.EncodeToString(hash.Sum(nil)[:6])
}

func renderSiteSocialCardHTML(card SiteSocialCard, brandFontURL, chalkFontURL template.URL) ([]byte, error) {
	var profileFont template.URL
	if card.Kind == "person" || card.Kind == "whois" {
		profileFont = socialCardProfileURL
	}
	var projectSans, projectMono, projectMonoBold template.URL
	if card.Kind == "project" || card.Kind == "award-winner" || card.Kind == "contact" || card.Kind == "api" {
		projectSans, projectMono, projectMonoBold = socialCardPlexSansURL, socialCardPlexMonoURL, socialCardPlexMonoBoldURL
	}
	var editorialSans template.URL
	if card.Kind == "conference" || card.Kind == "passes" {
		editorialSans = socialCardArchivoURL
	}
	team := make([]siteSocialCardTemplateMember, 0, min(6, len(card.Team)))
	for _, member := range card.Team[:min(6, len(card.Team))] {
		words := strings.Fields(member.Name)
		initials := "+"
		if len(words) > 0 {
			initials = string([]rune(words[0])[0])
			if len(words) > 1 {
				initials += string([]rune(words[len(words)-1])[0])
			}
		}
		team = append(team, siteSocialCardTemplateMember{Name: member.Name, Photo: template.URL(member.Photo), Initials: strings.ToUpper(initials)})
	}
	images := make([]siteSocialCardTemplateImage, 0, len(card.Images))
	for index, raw := range card.Images {
		if strings.TrimSpace(raw) != "" {
			label := ""
			if index < len(card.ImageLabels) {
				label = card.ImageLabels[index]
			}
			sublabel := ""
			if index < len(card.ImageSublabels) {
				sublabel = card.ImageSublabels[index]
			}
			images = append(images, siteSocialCardTemplateImage{URL: template.URL(raw), Label: label, Sublabel: sublabel})
		}
	}
	sponsors := make([]siteSocialCardTemplateImage, 0, len(card.SponsorLogos))
	for index, raw := range card.SponsorLogos {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		name := ""
		if index < len(card.SponsorNames) {
			name = card.SponsorNames[index]
		}
		sponsors = append(sponsors, siteSocialCardTemplateImage{URL: template.URL(raw), Label: name})
	}
	poweredBy := make([]siteSocialCardTemplateImage, 0, len(card.PoweredByLogos))
	for index, raw := range card.PoweredByLogos {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		name := ""
		if index < len(card.PoweredByNames) {
			name = card.PoweredByNames[index]
		}
		poweredBy = append(poweredBy, siteSocialCardTemplateImage{URL: template.URL(raw), Label: name})
	}
	mapPoints := make([]siteSocialCardTemplateMapPoint, 0, len(card.MapPoints))
	for _, point := range card.MapPoints {
		x := max(0, min(100, point.X))
		y := max(0, min(100, point.Y))
		mapPoints = append(mapPoints, siteSocialCardTemplateMapPoint{
			Style:    template.CSS(fmt.Sprintf("left:%.2f%%;top:%.2f%%;", x, y)),
			Upcoming: point.Upcoming,
		})
	}
	card.FundingPercent = max(0, min(100, card.FundingPercent))
	var rendered bytes.Buffer
	accent := socialCardColor(card.AccentColor, "#0a0a0a")
	ink := socialCardColor(card.TextColor, "#f6f1e8")
	awardValueWhole, awardValueDecimal, awardValueUnit := splitCompactSocialCardValue(card.Value)
	if err := siteSocialCardTemplate.Execute(&rendered, siteSocialCardTemplateData{
		SiteSocialCard:         card,
		BrandFontURL:           brandFontURL,
		FrontierFontURL:        socialCardFrontierURL,
		ProfileFontURL:         profileFont,
		ChalkFontURL:           chalkFontURL,
		ProjectSansFontURL:     projectSans,
		ProjectMonoFontURL:     projectMono,
		ProjectMonoBoldFontURL: projectMonoBold,
		EditorialSansFontURL:   editorialSans,
		CardHeroImage:          template.URL(card.HeroImage),
		CardSponsors:           sponsors,
		CardPoweredBy:          poweredBy,
		CardImages:             images,
		CardTeam:               team,
		TeamOverflow:           max(0, len(card.Team)-len(team)),
		CardMapImage:           template.URL(card.MapImage),
		CardMapPoints:          mapPoints,
		CardStyle:              template.CSS("--card-accent:" + accent + ";--card-ink:" + ink + ";"),
		AwardValueWhole:        awardValueWhole,
		AwardValueDecimal:      awardValueDecimal,
		AwardValueUnit:         awardValueUnit,
	}); err != nil {
		return nil, fmt.Errorf("render site social card template: %w", err)
	}
	return rendered.Bytes(), nil
}

func splitCompactSocialCardValue(value string) (whole, decimal, unit string) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", "", ""
	}
	last := value[len(value)-1]
	if last == 'M' || last == 'k' || last == 'K' {
		unit = value[len(value)-1:]
		value = value[:len(value)-1]
	}
	if dot := strings.IndexByte(value, '.'); dot >= 0 {
		whole = value[:dot]
		decimal = value[dot:]
		if strings.Trim(decimal[1:], "0") == "" {
			decimal = ""
		}
	} else {
		whole = value
	}
	if whole == "" {
		whole = "0"
	}
	return whole, decimal, unit
}

func socialCardColor(value, fallback string) string {
	value = strings.TrimSpace(value)
	if len(value) != 7 || value[0] != '#' {
		return fallback
	}
	for _, r := range value[1:] {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')) {
			return fallback
		}
	}
	return value
}

func RenderSiteSocialCardHTML(card SiteSocialCard) ([]byte, error) {
	return renderSiteSocialCardHTML(card, template.URL("/static/fonts/Ubuntu-BoldItalic.ttf"), template.URL("/static/fonts/PermanentMarker-Regular.ttf"))
}

func renderSocialCardHTML(productImageURL template.URL, productName, productPrice string, brandFontURL template.URL) ([]byte, error) {
	var rendered bytes.Buffer
	if err := socialCardTemplate.Execute(&rendered, socialCardTemplateData{
		ProductImageURL: productImageURL,
		ProductName:     strings.TrimSpace(productName),
		ProductPrice:    strings.TrimSpace(productPrice),
		BrandFontURL:    brandFontURL,
		FrontierFontURL: socialCardFrontierURL,
	}); err != nil {
		return nil, fmt.Errorf("render social card template: %w", err)
	}
	return rendered.Bytes(), nil
}

// RenderSocialCardHTML renders the editable card template for browser previews.
// It accepts site-relative and HTTP(S) product-image URLs; local file URLs are
// reserved for the internal image-generation path below.
func RenderSocialCardHTML(productImageURL, productName, productPrice string) ([]byte, error) {
	productImageURL = strings.TrimSpace(productImageURL)
	if productImageURL == "" {
		return nil, fmt.Errorf("product image URL is required")
	}
	parsed, err := url.Parse(productImageURL)
	if err != nil {
		return nil, fmt.Errorf("parse product image URL: %w", err)
	}
	if parsed.Scheme != "" && parsed.Scheme != "http" && parsed.Scheme != "https" {
		return nil, fmt.Errorf("unsupported product image URL scheme %q", parsed.Scheme)
	}
	return renderSocialCardHTML(
		template.URL(productImageURL),
		productName,
		productPrice,
		template.URL("/static/fonts/Ubuntu-BoldItalic.ttf"),
	)
}

// MakeAVIF transcodes any image bytes into AVIF. When `size > 0`, the
// output is force-scaled to size×size with lanczos resampling (used
// by the speaker-photo pipeline, where photos are pre-cropped square).
// When `size <= 0`, the original aspect ratio is preserved — used by
// talk cliparts which aren't all square.
func MakeAVIF(data []byte, size int) ([]byte, error) {
	filter := ""
	if size > 0 {
		filter = fmt.Sprintf("scale=%d:%d:flags=lanczos", size, size)
	}
	return makeAVIF(data, filter, false)
}

// MakeArtworkAVIF bounds both dimensions without upscaling or cropping.
func MakeArtworkAVIF(data []byte) ([]byte, error) {
	return makeAVIF(data, "scale=w='min(1920,iw)':h='min(1920,ih)':force_original_aspect_ratio=decrease:flags=lanczos", true)
}
func makeAVIF(data []byte, filter string, artwork bool) ([]byte, error) {
	in, err := os.CreateTemp("", "imgproc-in-*")
	if err != nil {
		return nil, fmt.Errorf("tempfile: %w", err)
	}
	defer os.Remove(in.Name())
	if _, err := in.Write(data); err != nil {
		in.Close()
		return nil, fmt.Errorf("write input: %w", err)
	}
	in.Close()

	out, err := os.CreateTemp("", "imgproc-out-*.avif")
	if err != nil {
		return nil, fmt.Errorf("tempfile: %w", err)
	}
	outName := out.Name()
	out.Close()
	defer os.Remove(outName)

	ctx, cancel := context.WithTimeout(context.Background(), ffmpegTimeout)
	defer cancel()

	args := []string{
		"-hide_banner", "-loglevel", "error", "-y",
		"-i", in.Name(),
	}
	if filter != "" {
		args = append(args, "-vf", filter)
	}
	if artwork {
		args = append(args, "-frames:v", "1", "-crf", "28")
	}
	args = append(args,
		"-c:v", "libaom-av1",
		"-still-picture", "1",
		"-cpu-used", "8",
		outName,
	)

	cmd := exec.CommandContext(ctx, "ffmpeg", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("ffmpeg avif: %w (stderr: %s)", err, stderr.String())
	}
	return os.ReadFile(outName)
}

// MakeSocialCardJPEG renders merch_social_card.html in headless Chrome and
// returns a large-card JPEG suitable for X and Open Graph link previews.
func MakeSocialCardJPEG(data []byte, productName, productPrice string) ([]byte, error) {
	in, err := os.CreateTemp("", "imgproc-social-in-*")
	if err != nil {
		return nil, fmt.Errorf("tempfile: %w", err)
	}
	defer os.Remove(in.Name())
	if _, err := in.Write(data); err != nil {
		in.Close()
		return nil, fmt.Errorf("write input: %w", err)
	}
	in.Close()

	htmlFile, err := os.CreateTemp("", "imgproc-social-card-*.html")
	if err != nil {
		return nil, fmt.Errorf("tempfile: %w", err)
	}
	htmlName := htmlFile.Name()
	defer os.Remove(htmlName)

	imageURL := (&url.URL{Scheme: "file", Path: in.Name()}).String()
	brandFontURL := "data:font/ttf;base64," + base64.StdEncoding.EncodeToString(socialCardBrandFont)
	renderedHTML, err := renderSocialCardHTML(template.URL(imageURL), productName, productPrice, template.URL(brandFontURL))
	if err != nil {
		htmlFile.Close()
		return nil, err
	}
	if _, err := htmlFile.Write(renderedHTML); err != nil {
		htmlFile.Close()
		return nil, fmt.Errorf("write social card template: %w", err)
	}
	if err := htmlFile.Close(); err != nil {
		return nil, fmt.Errorf("close social card template: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), socialCardRenderTimeout)
	defer cancel()
	select {
	case socialCardChromeSlots <- struct{}{}:
		defer func() { <-socialCardChromeSlots }()
	case <-ctx.Done():
		return nil, fmt.Errorf("wait for social card renderer: %w", ctx.Err())
	}

	opts := append([]chromedp.ExecAllocatorOption{}, chromedp.DefaultExecAllocatorOptions[:]...)
	opts = append(opts, chromedp.Flag("allow-file-access-from-files", true))
	allocCtx, cancelAlloc := chromedp.NewExecAllocator(ctx, opts...)
	defer cancelAlloc()
	browserCtx, cancelBrowser := chromedp.NewContext(allocCtx)
	defer cancelBrowser()

	pageURL := (&url.URL{Scheme: "file", Path: htmlName}).String()
	err = chromedp.Do(browserCtx,
		chromedp.EmulateViewport(SocialCardWidth, SocialCardHeight),
		chromedp.Navigate(pageURL),
	)
	if err != nil {
		return nil, fmt.Errorf("navigate social card HTML: %w", err)
	}
	imageLoaded, err := chromedp.Run(browserCtx, chromedp.Evaluate[bool](`(() => {
		const image = document.getElementById("product-image");
		return Boolean(image && image.complete && image.naturalWidth > 0 && image.naturalHeight > 0);
	})()`))
	if err != nil {
		return nil, fmt.Errorf("check social card image: %w", err)
	}
	screenshot, err := chromedp.Run(browserCtx, chromedp.CaptureScreenshot())
	if err != nil {
		return nil, fmt.Errorf("render social card HTML: %w", err)
	}
	if !imageLoaded {
		return nil, fmt.Errorf("render social card HTML: product image could not be loaded")
	}
	card, err := png.Decode(bytes.NewReader(screenshot))
	if err != nil {
		return nil, fmt.Errorf("decode social card screenshot: %w", err)
	}
	var output bytes.Buffer
	if err := jpeg.Encode(&output, card, &jpeg.Options{Quality: 90}); err != nil {
		return nil, fmt.Errorf("encode social card JPEG: %w", err)
	}
	return output.Bytes(), nil
}

// MakeSiteSocialCardJPEG renders the shared page-card template in headless
// Chrome. Unlike the merch renderer, its source images are already-public URLs.
func MakeSiteSocialCardJPEG(card SiteSocialCard) ([]byte, error) {
	htmlFile, err := os.CreateTemp("", "imgproc-site-social-card-*.html")
	if err != nil {
		return nil, fmt.Errorf("tempfile: %w", err)
	}
	htmlName := htmlFile.Name()
	defer os.Remove(htmlName)

	brandFontURL := "data:font/ttf;base64," + base64.StdEncoding.EncodeToString(socialCardBrandFont)
	chalkFontURL := "data:font/ttf;base64," + base64.StdEncoding.EncodeToString(socialCardChalkFont)
	renderedHTML, err := renderSiteSocialCardHTML(card, template.URL(brandFontURL), template.URL(chalkFontURL))
	if err != nil {
		htmlFile.Close()
		return nil, err
	}
	if _, err := htmlFile.Write(renderedHTML); err != nil {
		htmlFile.Close()
		return nil, fmt.Errorf("write site social card template: %w", err)
	}
	if err := htmlFile.Close(); err != nil {
		return nil, fmt.Errorf("close site social card template: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), socialCardRenderTimeout)
	defer cancel()
	select {
	case socialCardChromeSlots <- struct{}{}:
		defer func() { <-socialCardChromeSlots }()
	case <-ctx.Done():
		return nil, fmt.Errorf("wait for social card renderer: %w", ctx.Err())
	}

	opts := append([]chromedp.ExecAllocatorOption{}, chromedp.DefaultExecAllocatorOptions[:]...)
	opts = append(opts, chromedp.Flag("allow-file-access-from-files", true))
	allocCtx, cancelAlloc := chromedp.NewExecAllocator(ctx, opts...)
	defer cancelAlloc()
	browserCtx, cancelBrowser := chromedp.NewContext(allocCtx)
	defer cancelBrowser()

	pageURL := (&url.URL{Scheme: "file", Path: htmlName}).String()
	err = chromedp.Do(browserCtx,
		chromedp.EmulateViewport(SocialCardWidth, SocialCardHeight),
		chromedp.Navigate(pageURL),
		chromedp.WaitVisible(chromedp.CSS(`[data-card-ready="true"]`)),
	)
	if err != nil {
		return nil, fmt.Errorf("navigate site social card HTML: %w", err)
	}
	screenshot, err := chromedp.Run(browserCtx, chromedp.CaptureScreenshot())
	if err != nil {
		return nil, fmt.Errorf("render site social card HTML: %w", err)
	}
	decoded, err := png.Decode(bytes.NewReader(screenshot))
	if err != nil {
		return nil, fmt.Errorf("decode site social card screenshot: %w", err)
	}
	var output bytes.Buffer
	if err := jpeg.Encode(&output, decoded, &jpeg.Options{Quality: 90}); err != nil {
		return nil, fmt.Errorf("encode site social card JPEG: %w", err)
	}
	return output.Bytes(), nil
}
