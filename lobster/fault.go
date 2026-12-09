package main

import (
	"errors"
	"net/http"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginabi"
)

// pluginFault is an RPC failure that carries an HTTP status, so the host can
// classify it instead of collapsing every plugin error into a generic 500.
//
// The host's cooldown scheduler dispatches on the status code attached to the
// error envelope: 402/403 park the credential for 30 minutes, 429 applies the
// quota backoff ladder, and 0 falls back to the one-minute transient cooldown.
// Wrapping "insufficient_credit" as a plain fmt.Errorf therefore never cooled
// an exhausted LobsterAI credential for longer than a minute.
type pluginFault struct {
	code   string
	status int
	msg    string
	cause  error
}

// Error keeps the original message so host logs stay readable.
func (e *pluginFault) Error() string {
	if e == nil {
		return ""
	}
	return e.msg
}

// Unwrap exposes the upstream error for errors.Is / errors.As callers.
func (e *pluginFault) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.cause
}

// newPluginFault builds a classified RPC failure.
func newPluginFault(code string, status int, message string, cause error) *pluginFault {
	return &pluginFault{code: code, status: status, msg: message, cause: cause}
}

// faultEnvelope renders a pluginFault as an error envelope carrying http_status.
// It reports false for unclassified errors, which must keep the legacy shape.
func faultEnvelope(err error) ([]byte, bool) {
	var fault *pluginFault
	if !errors.As(err, &fault) || fault == nil {
		return nil, false
	}
	raw, errMarshal := pluginabi.NewErrorEnvelope(fault.code, fault.msg, fault.status)
	if errMarshal != nil {
		return nil, false
	}
	return raw, true
}

// quotaFault classifies an exhausted balance. 402 is used instead of 429 on
// purpose: the host's 402 branch parks the credential for a fixed 30 minutes
// immediately, while 429 starts at a 10-second floor and needs several failures
// before the backoff ladder becomes quiet. LobsterAI refills +100 credits per
// daily check-in, so a 30-minute park loses nothing but stops the account from
// absorbing one doomed upstream call per minute.
func quotaFault(err error) error {
	return newPluginFault("credential_quota", http.StatusPaymentRequired, "insufficient_credit: "+err.Error(), err)
}
