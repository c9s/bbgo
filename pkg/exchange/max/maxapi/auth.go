package maxapi

type AuthMessage struct {
	Action    string   `json:"action,omitempty"`
	APIKey    string   `json:"apiKey,omitempty"`
	Nonce     int64    `json:"nonce,omitempty"`
	Signature string   `json:"signature,omitempty"`
	ID        string   `json:"id,omitempty"`
	Filters   []string `json:"filters,omitempty"`

	// SubAccount is the SN of the sub-account to access, this is only for master account.
	SubAccount string `json:"subAccount,omitempty"`
}

type AuthEvent struct {
	Event     string `json:"e"`
	ID        string `json:"i"`
	Timestamp int64  `json:"T"`
}
