package cache

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"syscall"

	"github.com/Takishima/nix-ready/internal/proxy"
)

var (
	errTimedOut       = errors.New("the network did not answer in time")
	errHostName       = errors.New("the host name could not be looked up")
	errNoConnection   = errors.New("the connection could not be opened")
	errSOCKS          = errors.New("the SOCKS proxy did not open the connection")
	errCutShort       = errors.New("the connection closed before the answer was complete")
	errUnreadable     = errors.New("the answer could not be read")
	errUntrusted      = errors.New("the certificate is not signed by a trusted authority")
	errOtherName      = errors.New("the certificate is for another name")
	errExpired        = errors.New("the certificate has expired or is not valid yet")
	errBadCertificate = errors.New("the certificate is not valid")
)

// Go's own error may quote what the cache or the proxy sent.
func inOwnWords(err error) error {
	var (
		unusable    *proxy.VariableError
		refused     tunnelRefused
		timeout     interface{ Timeout() bool }
		step        *net.OpError
		certificate *tls.CertificateVerificationError
		lookup      *net.DNSError
		errno       syscall.Errno
	)
	errors.As(err, &step)
	switch {
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, errTooLarge):
		return errTooLarge
	case errors.As(err, &unusable):
		return unusable
	case errors.As(err, &refused):
		return refused
	case errors.Is(err, context.DeadlineExceeded):
		return context.DeadlineExceeded
	case errors.As(err, &timeout) && timeout.Timeout():
		return errTimedOut
	case step != nil && step.Op == "socks connect":
		return errSOCKS
	case errors.As(err, &certificate):
		return aboutTheCertificate(certificate.Err)
	case errors.As(err, &lookup):
		return errHostName
	case errors.As(err, &errno):
		return errno
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return errCutShort
	case step != nil && (step.Op == "dial" || step.Op == "proxyconnect"):
		return errNoConnection
	}
	return errUnreadable
}

func aboutTheCertificate(err error) error {
	var (
		authority x509.UnknownAuthorityError
		name      x509.HostnameError
		invalid   x509.CertificateInvalidError
	)
	switch {
	case errors.As(err, &authority):
		return errUntrusted
	case errors.As(err, &name):
		return errOtherName
	case errors.As(err, &invalid) && invalid.Reason == x509.Expired:
		return errExpired
	}
	return errBadCertificate
}
