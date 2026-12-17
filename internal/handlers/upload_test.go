package handlers

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"
)

func multipartUploadRequest(t *testing.T, filename string, body []byte) *http.Request {
	return multipartUploadRequestForField(t, "photo", filename, body)
}

func multipartUploadRequestForField(t *testing.T, field string, filename string, body []byte) *http.Request {
	t.Helper()
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	part, err := writer.CreateFormFile(field, filename)
	if err != nil {
		t.Fatalf("CreateFormFile: %s", err)
	}
	if _, err := part.Write(body); err != nil {
		t.Fatalf("part.Write: %s", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("writer.Close: %s", err)
	}
	req, err := http.NewRequest("POST", "/upload", &buf)
	if err != nil {
		t.Fatalf("NewRequest: %s", err)
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	return req
}

func TestReadMultipartFileRejectsSpoofedImageExtension(t *testing.T) {
	req := multipartUploadRequest(t, "payload.png", []byte("<html><script>alert(1)</script></html>"))

	if err := req.ParseMultipartForm(maxUploadFileBytes); err != nil {
		t.Fatalf("ParseMultipartForm: %s", err)
	}
	if _, _, _, err := readMultipartFile(req, "photo"); err == nil {
		t.Fatal("expected spoofed .png upload to fail")
	}
}

func TestReadMultipartFileAcceptsSniffedPNG(t *testing.T) {
	png := []byte{
		0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n',
		0x00, 0x00, 0x00, 0x0d, 'I', 'H', 'D', 'R',
		0x00, 0x00, 0x00, 0x01,
	}
	req := multipartUploadRequest(t, "image.bin", png)

	if err := req.ParseMultipartForm(maxUploadFileBytes); err != nil {
		t.Fatalf("ParseMultipartForm: %s", err)
	}
	_, contentType, ext, err := readMultipartFile(req, "photo")
	if err != nil {
		t.Fatalf("readMultipartFile: %s", err)
	}
	if contentType != "image/png" {
		t.Fatalf("contentType = %q, want image/png", contentType)
	}
	if ext != ".png" {
		t.Fatalf("ext = %q, want canonical extension .png", ext)
	}
}

func TestReadMultipartFileAcceptsAVIFByBrand(t *testing.T) {
	avif := []byte{
		0x00, 0x00, 0x00, 0x18, 'f', 't', 'y', 'p',
		'a', 'v', 'i', 'f', 0x00, 0x00, 0x00, 0x00,
		'a', 'v', 'i', 'f',
	}
	req := multipartUploadRequest(t, "image.avif", avif)

	if err := req.ParseMultipartForm(maxUploadFileBytes); err != nil {
		t.Fatalf("ParseMultipartForm: %s", err)
	}
	_, contentType, ext, err := readMultipartFile(req, "photo")
	if err != nil {
		t.Fatalf("readMultipartFile: %s", err)
	}
	if contentType != "image/avif" {
		t.Fatalf("contentType = %q, want image/avif", contentType)
	}
	if ext != ".avif" {
		t.Fatalf("ext = %q, want .avif", ext)
	}
}

func TestReadMultipartFileRejectsSVGByDefault(t *testing.T) {
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1 1"></svg>`)
	req := multipartUploadRequest(t, "logo.svg", svg)

	if err := req.ParseMultipartForm(maxUploadFileBytes); err != nil {
		t.Fatalf("ParseMultipartForm: %s", err)
	}
	if _, _, _, err := readMultipartFile(req, "photo"); err == nil {
		t.Fatal("expected generic image upload to reject SVG")
	}
}

func TestReadMultipartLogoFileAcceptsSVG(t *testing.T) {
	svg := []byte(`<?xml version="1.0" encoding="UTF-8"?><svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10"><path d="M0 0h10v10H0z"/></svg>`)
	req := multipartUploadRequestForField(t, "logo", "logo.svg", svg)

	if err := req.ParseMultipartForm(maxUploadFileBytes); err != nil {
		t.Fatalf("ParseMultipartForm: %s", err)
	}
	_, contentType, ext, err := readMultipartLogoFile(req, "logo")
	if err != nil {
		t.Fatalf("readMultipartLogoFile: %s", err)
	}
	if contentType != "image/svg+xml" {
		t.Fatalf("contentType = %q, want image/svg+xml", contentType)
	}
	if ext != ".svg" {
		t.Fatalf("ext = %q, want .svg", ext)
	}
}

func TestReadMultipartLogoFileSVGExports(t *testing.T) {
	const logo = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10"><style>.mark{fill:#111}</style><path class="mark" d="M0 0h10v10H0z"/></svg>`
	for _, header := range []string{
		"<!-- Generator: vector editor -->\n",
		"\xef\xbb\xbf\n<!-- Exported artwork -->\n",
		`<?xml version="1.0" encoding="UTF-8"?><!--` + strings.Repeat("copyright ", 80) + "-->\n",
		`<!DOCTYPE svg PUBLIC "-//W3C//DTD SVG 1.1//EN" "http://www.w3.org/Graphics/SVG/1.1/DTD/svg11.dtd">`,
	} {
		svg := []byte(header + logo)
		req := multipartUploadRequestForField(t, "LogoLightFile", "dark.SVG", svg)
		raw, contentType, ext, err := readMultipartLogoFile(req, "LogoLightFile")
		if err != nil || contentType != "image/svg+xml" || ext != ".svg" || !bytes.Equal(raw, svg) {
			t.Errorf("SVG starting with %.32q: got %q, %q, %v, want unchanged SVG", header, contentType, ext, err)
		}
	}
}

func TestReadMultipartLogoFileRejectsInvalidSVG(t *testing.T) {
	for _, body := range []string{
		`<?xml version="1.0"?><html><svg/></html>`,
		`<!-- <svg/> --><html/>`,
		`<svg-icon/>`, `<svg>`, `<svg/><svg/>`, `<svg/>trailing text`,
		`<svg xmlns="http://www.w3.org/1999/xhtml"/>`,
		`<!-- Exported --><svg><script>alert(1)</script></svg>`,
		`<svg onload = "alert(1)"/>`,
		`<svg><g onclick="alert(1)"/></svg>`,
		`<svg><a href="java&#x73;cript:alert(1)"/></svg>`,
		`<svg><foreignObject/></svg>`,
		`<!DOCTYPE svg [<!ENTITY label "test">]><svg/>`,
	} {
		req := multipartUploadRequestForField(t, "LogoDarkFile", "light.svg", []byte(body))
		if _, _, _, err := readMultipartLogoFile(req, "LogoDarkFile"); err != errInvalidSVG {
			t.Errorf("invalid SVG %q: got %v, want errInvalidSVG", body, err)
		}
	}
}

func TestOrganizationLogoUploadError(t *testing.T) {
	for _, tc := range []struct {
		field string
		err   error
		logo  string
		hint  string
	}{
		{"LogoLightFile", errInvalidSVG, "dark logo", "plain SVG"},
		{"LogoDarkFile", errUploadTooLarge, "light logo", "10 MB"},
		{"LogoLightFile", errEmptyImage, "dark logo", "empty"},
		{"LogoDarkFile", http.ErrMissingFile, "light logo", "required"},
	} {
		message := organizationLogoUploadError(tc.field, tc.err)
		if !strings.Contains(message, tc.logo) || !strings.Contains(message, tc.hint) {
			t.Errorf("%s: %v: got %q", tc.field, tc.err, message)
		}
	}
}

func TestReadMultipartPresentationFileAcceptsPDF(t *testing.T) {
	req := multipartUploadRequestForField(t, "slides", "deck.pdf", []byte("%PDF-1.7\n"))

	if err := req.ParseMultipartForm(maxPresentationBytes); err != nil {
		t.Fatalf("ParseMultipartForm: %s", err)
	}
	_, contentType, ext, err := readMultipartPresentationFile(req, "slides")
	if err != nil {
		t.Fatalf("readMultipartPresentationFile: %s", err)
	}
	if contentType != "application/pdf" {
		t.Fatalf("contentType = %q, want application/pdf", contentType)
	}
	if ext != ".pdf" {
		t.Fatalf("ext = %q, want .pdf", ext)
	}
}

func TestReadMultipartPresentationFileRejectsUnsupportedExtension(t *testing.T) {
	req := multipartUploadRequestForField(t, "slides", "deck.txt", []byte("slides"))

	if err := req.ParseMultipartForm(maxPresentationBytes); err != nil {
		t.Fatalf("ParseMultipartForm: %s", err)
	}
	if _, _, _, err := readMultipartPresentationFile(req, "slides"); err == nil {
		t.Fatal("expected unsupported presentation extension to fail")
	}
}
