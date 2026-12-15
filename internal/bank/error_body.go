package bank

import (
	"encoding/json"
	"regexp"
	"strings"
)

var (
	bankCardField        = regexp.MustCompile(`(?i)^(?:card[_-]?number|pan|cvv2?|cvc2?|security[_-]?code)$`)
	bankJSONString       = regexp.MustCompile(`("(?:[^"\\]|\\.)*")(\s*:)?`)
	cardNumberSeparators = strings.NewReplacer(" ", "", "-", "")
)

func (p PaymentRequest) retainErrorBody(body []byte) string {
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

func (p PaymentRequest) containsSubmittedCardData(text string) bool {
	return (p.CVV != "" && strings.Contains(text, p.CVV)) ||
		(p.CardNumber != "" && strings.Contains(cardNumberSeparators.Replace(text), p.CardNumber))
}
