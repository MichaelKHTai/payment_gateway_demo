package imposter

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

var (
	bankCardField  = regexp.MustCompile(`(?i)^(?:card[ _-]?number|pan|cvv2?|cvc2?|security[ _-]?code)$`)
	bankJSONString = regexp.MustCompile(`("(?:[^"\\]|\\.)*")(\s*:)?`)
)

func (p paymentRequest) retainErrorBody(body []byte) string {
	if len(body) > maxResponseBytes {
		return ""
	}
	text := string(body)
	if p.containsSubmittedCardData(text) {
		return ""
	}
	for _, token := range bankJSONString.FindAllStringSubmatch(text, -1) {
		var decoded string
		if json.Unmarshal([]byte(token[1]), &decoded) != nil {
			continue
		}
		if (token[2] != "" && bankCardField.MatchString(decoded)) || p.containsSubmittedCardData(decoded) {
			return ""
		}
	}
	return text
}

func (p paymentRequest) containsSubmittedCardData(text string) bool {
	compact := strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.Is(unicode.Pd, r) {
			return -1
		}
		return r
	}, text)
	if p.CardNumber != "" && strings.Contains(compact, p.CardNumber) {
		return true
	}
	if p.CVV == "" {
		return false
	}
	if strings.Contains(compact, p.CVV) {
		return true
	}

	// The bank may render a CVV as a number and omit leading zeroes.
	numericCVV := strings.TrimLeft(p.CVV, "0")
	if numericCVV == p.CVV {
		return false
	}
	if numericCVV == "" {
		numericCVV = "0"
	}
	numbers := strings.FieldsFunc(text, func(r rune) bool { return r < '0' || r > '9' })
	return slices.Contains(numbers, numericCVV)
}
