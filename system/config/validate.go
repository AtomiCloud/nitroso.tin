package config

import (
	"errors"
	"strings"
)

// ValidateEnricherLogin requires the KTMB login email the enricher-account
// commands sign in with. There is deliberately no committed default: an
// account must come from the environment/secret, never from the repo. The
// message names the key only, never a value.
func (c RootConfig) ValidateEnricherLogin() error {
	if strings.TrimSpace(c.Enricher.Email) == "" {
		return errors.New("enricher.email is required (set ATOMI_ENRICHER__EMAIL); no default account is committed")
	}
	return nil
}

// ValidateBuyerContact requires the contact number the buyer submits to KTMB.
// There is no committed default (it would be a real person's number in a
// public repo); it must come from the environment/secret. Key name only.
func (c RootConfig) ValidateBuyerContact() error {
	if strings.TrimSpace(c.Buyer.ContactNumber) == "" {
		return errors.New("buyer.contactNumber is required (set ATOMI_BUYER__CONTACTNUMBER); no default number is committed")
	}
	return nil
}
