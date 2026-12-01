package handlers

import (
	"btcpp-web/external/spaces"
	"btcpp-web/internal/config"
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"strings"
)

type trackArtworkUploader func(confID, mime, ext string, raw []byte) (string, error)

func uploadTrackArtwork(confID, mime, ext string, raw []byte) (string, error) {
	if !spaces.IsConfigured() {
		return "", fmt.Errorf("image storage is not configured")
	}
	uploaded, err := storeEventArtwork(confID, "tracks", mime, ext, raw, nil, spaces.UploadImmutable)
	if err != nil {
		return "", fmt.Errorf("could not upload artwork; please try again")
	}
	return uploaded.Original, nil
}

// Upload only stages an immutable image. Saving the track applies it together
// with the other edits, under the existing revision check.
func eventTrackArtworkUpload(w http.ResponseWriter, r *http.Request, app *config.AppContext, upload trackArtworkUploader) {
	id, conf, _ := wizardIdentity(w, r, app)
	if id == nil {
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	limitRequestBody(w, r, 12<<20)
	// Require the header before parsing the multipart body.
	if r.Header.Get("X-CSRF-Token") == "" {
		wizardJSON(w, 403, map[string]string{"error": "Your form expired. Reload and try again."})
		return
	}
	if !wizardCSRF(w, r, app) {
		return
	}
	if err := r.ParseMultipartForm(12 << 20); err != nil {
		wizardError(w, fmt.Errorf("upload an image smaller than 10 MB"))
		return
	}
	defer r.MultipartForm.RemoveAll()
	file, header, err := r.FormFile("file")
	if err != nil {
		wizardError(w, fmt.Errorf("choose an image"))
		return
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, (10<<20)+1))
	if err != nil || len(raw) > 10<<20 {
		wizardError(w, fmt.Errorf("image must be at most 10 MB"))
		return
	}
	mime, ext, err := validateTrackArtwork(header.Filename, raw)
	if err != nil {
		wizardError(w, err)
		return
	}
	imageURL, err := upload(conf.Ref, mime, ext, raw)
	if err != nil {
		wizardError(w, err)
		return
	}
	wizardJSON(w, 200, map[string]string{"url": imageURL})
}

func validateTrackArtwork(filename string, raw []byte) (string, string, error) {
	mime, ext, err := validateEventArtwork("track", filename, raw)
	if err != nil || mime != "image/svg+xml" {
		return mime, ext, err
	}
	// Keep uploads self-contained vector images. No scripts, embedded documents,
	// external resources, or CSS; export as a plain SVG if an editor adds these.
	allowed := map[string]bool{}
	for _, name := range strings.Fields("svg g defs path rect circle ellipse line polyline polygon text tspan title desc linearGradient radialGradient stop clipPath mask pattern symbol use") {
		allowed[name] = true
	}
	decoder := xml.NewDecoder(bytes.NewReader(raw))
	depth, roots := 0, 0
	invalid := func() (string, string, error) {
		return "", "", fmt.Errorf("use a plain SVG without scripts, embedded images, or external links")
	}
	for {
		token, e := decoder.Token()
		if e == io.EOF {
			break
		}
		if e != nil {
			return invalid()
		}
		switch v := token.(type) {
		case xml.StartElement:
			if !allowed[v.Name.Local] || (v.Name.Space != "" && v.Name.Space != "http://www.w3.org/2000/svg") {
				return invalid()
			}
			if depth == 0 {
				roots++
				if v.Name.Local != "svg" || roots > 1 {
					return invalid()
				}
			}
			depth++
			for _, a := range v.Attr {
				name, value := strings.ToLower(a.Name.Local), strings.ToLower(strings.TrimSpace(a.Value))
				if strings.HasPrefix(name, "on") || name == "base" || strings.Contains(value, "javascript:") || strings.Contains(value, "expression(") {
					return invalid()
				}
				if name == "href" && !strings.HasPrefix(value, "#") {
					return invalid()
				}
				// Presentation attributes may reference local gradients and clipping paths.
				if strings.Contains(value, "url(") && !strings.HasPrefix(value, "url(#") {
					return invalid()
				}
				if name == "style" {
					return invalid()
				}
			}
		case xml.EndElement:
			depth--
		case xml.Directive:
			return invalid()
		case xml.ProcInst:
			if v.Target != "xml" {
				return invalid()
			}
		case xml.CharData:
			if depth == 0 && strings.TrimSpace(string(v)) != "" {
				return invalid()
			}
		}
	}
	if roots != 1 || depth != 0 {
		return invalid()
	}
	return mime, ext, nil
}
