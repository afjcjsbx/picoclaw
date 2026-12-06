package api

import (
	"encoding/base64"
	"fmt"

	"rsc.io/qr"
)

// generateQRDataURI encodes the display payload as a QR code PNG.
func generateQRDataURI(content string) (string, error) {
	code, err := qr.Encode(content, qr.L)
	if err != nil {
		return "", fmt.Errorf("qr encode: %w", err)
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(code.PNG()), nil
}
