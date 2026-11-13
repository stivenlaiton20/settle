// Package ledger holds the rules of a double-entry ledger: what an account
// is, what makes a set of entries a valid posting, and what a posting does
// to the balances it touches.
//
// Nothing in this package talks to a database. The store locks the accounts
// a posting names and hands them to Posting.Apply; whether the posting is
// allowed is decided here, so the rules can be read and tested without one.
package ledger
