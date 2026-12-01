package static

import _ "embed"

// ArchivoFont is shared with rendered social images so they use the same type
// as the website without fetching fonts during image generation.
// Licensed under the SIL OFL; see fonts/Archivo-OFL.txt.
//
//go:embed fonts/Archivo.ttf
var ArchivoFont []byte
