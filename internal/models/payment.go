package models

type PostPaymentRequest struct {
	MerchantID  string  `json:"merchant_id" binding:"required" minLength:"1" example:"merchant-123"`
	RequestKey  string  `json:"request_key" binding:"required" minLength:"1" example:"order-123-payment-1"`
	CardNumber  *string `json:"card_number" binding:"required" minLength:"14" maxLength:"19" example:"2222405343248877"`
	ExpiryMonth *int    `json:"expiry_month" binding:"required" minimum:"1" maximum:"12"`
	ExpiryYear  *int    `json:"expiry_year" binding:"required"`
	Currency    *string `json:"currency" binding:"required" minLength:"3" maxLength:"3" example:"GBP"`
	Amount      *int    `json:"amount" binding:"required" minimum:"0" example:"100"`
	CVV         *string `json:"cvv" binding:"required" minLength:"3" maxLength:"4" example:"012"`
}

const (
	StatusAuthorized = "Authorized"
	StatusDeclined   = "Declined"
	StatusRejected   = "Rejected"
)

type PaymentType string

const (
	PaymentTypePayment      PaymentType = "payment"
	PaymentTypeVerification PaymentType = "verification"
)

type PostPaymentResponse struct {
	Id                 string      `json:"id" binding:"required"`
	PaymentStatus      string      `json:"payment_status" binding:"required" enums:"Authorized,Declined"`
	Type               PaymentType `json:"type" binding:"required"`
	CardNumberLastFour string      `json:"card_number_last_four" binding:"required" minLength:"4" maxLength:"4" example:"0123"`
	ExpiryMonth        int         `json:"expiry_month" binding:"required"`
	ExpiryYear         int         `json:"expiry_year" binding:"required"`
	Currency           string      `json:"currency" binding:"required" minLength:"3" maxLength:"3" example:"GBP"`
	Amount             int         `json:"amount" binding:"required" minimum:"0"`
}

type RejectedPaymentResponse struct {
	PaymentStatus string `json:"payment_status" binding:"required" enums:"Rejected"`
	Message       string `json:"message" binding:"required"`
}

type DuplicatePaymentResponse struct {
	ID      string `json:"id" binding:"required"`
	Message string `json:"message" binding:"required" example:"Duplicate payment request"`
}

type PaymentSubmission struct {
	Payment    PostPaymentResponse
	ProviderID string `json:"-"`
	Confirmed  bool
	BankErrors []BankError `json:"-"`
}

type BankError struct {
	HTTPStatus int
	Body       string
}

type ErrorResponse struct {
	Message string `json:"message" binding:"required"`
}
