package droppolicy

import (
	_ "embed"
	"fmt"
	"html"
	"net/url"
	"strings"
	"time"
)

// EmailLogoCID is the Content-ID of the embedded PocketContext Drop brand mark
// PNG attached inline to HTML emails so the exact brand logo renders reliably
// in Gmail, Apple Mail, Outlook, and Fastmail without external image requests.
const EmailLogoCID = "drop-logo.png"

//go:embed drop-logo.png
var EmailLogoPNG []byte

const (
	waitlistCodeExpiryLabel = "10 minutes"
	emailBetaBadgeHTML      = `<span style="display:inline-block;vertical-align:middle;margin-left:6px;padding:1px 6px;background:#e6f1eb;color:#275d45;font-size:9px;line-height:13px;font-weight:700;letter-spacing:0.7px;border-radius:4px">BETA</span>`
)

func emailBrandHeaderHTML(beta bool) string {
	badge := ""
	if beta {
		badge = emailBetaBadgeHTML
	}
	return `<table role="presentation" cellpadding="0" cellspacing="0" border="0"><tr>` +
		`<td style="vertical-align:middle;padding-right:10px">` +
		`<img src="cid:` + EmailLogoCID + `" width="32" height="32" alt="" style="display:block;width:32px;height:32px;border:0">` +
		`</td>` +
		`<td style="vertical-align:middle;line-height:1.15">` +
		`<div style="font-size:14px;line-height:17px;font-weight:600;letter-spacing:-0.2px;color:#11181c">PocketContext</div>` +
		`<div style="padding-top:2px;font-size:11px;line-height:14px;font-weight:700;letter-spacing:1.6px;color:#275d45">DROP` + badge + `</div>` +
		`</td></tr></table>`
}

type emailCard struct {
	beta          bool
	bodyRowsHTML  string
	footerDomain  string
	footerLabel   string
	footerNoteRaw string // pre-escaped HTML
}

func renderDropEmailHTML(c emailCard) string {
	footerRight := ""
	if c.footerDomain != "" {
		escDomain := html.EscapeString(c.footerDomain)
		footerRight = ` &middot; <a href="https://` + escDomain + `" style="color:#275d45;text-decoration:none">` + escDomain + `</a>`
	} else if c.footerLabel != "" {
		footerRight = ` &middot; ` + html.EscapeString(c.footerLabel)
	}
	footerNote := ""
	if c.footerNoteRaw != "" {
		footerNote = `<tr><td style="padding-top:8px;font-size:12px;line-height:18px;color:#5c6862">` + c.footerNoteRaw + `</td></tr>`
	}
	return `<!doctype html><html><body style="margin:0;padding:0;background:#f6f8f7">` +
		`<table role="presentation" width="100%" cellpadding="0" cellspacing="0" style="background:#f6f8f7"><tr><td align="center" style="padding:36px 16px">` +
		`<table role="presentation" width="100%" cellpadding="0" cellspacing="0" style="max-width:480px;background:#ffffff;border:1px solid #e3e8e5;border-radius:12px;font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',Helvetica,Arial,sans-serif;color:#2c3631">` +
		`<tr><td style="padding:32px 32px 28px"><table role="presentation" width="100%" cellpadding="0" cellspacing="0">` +
		`<tr><td style="padding-bottom:24px">` + emailBrandHeaderHTML(c.beta) + `</td></tr>` +
		c.bodyRowsHTML +
		`</table></td></tr>` +
		`<tr><td style="padding:18px 32px 22px;border-top:1px solid #e3e8e5;background:#f9fbfa;border-bottom-left-radius:12px;border-bottom-right-radius:12px">` +
		`<table role="presentation" width="100%" cellpadding="0" cellspacing="0">` +
		`<tr><td style="font-size:12px;line-height:18px;color:#5c6862"><strong style="color:#11181c">PocketContext Drop</strong>` + footerRight + `</td></tr>` +
		footerNote +
		`</table></td></tr>` +
		`</table></td></tr></table></body></html>`
}

func emailCodeBoxRowHTML(code string) string {
	esc := html.EscapeString(code)
	return `<tr><td align="center" style="padding-bottom:18px">` +
		`<table role="presentation" width="100%" cellpadding="0" cellspacing="0" style="background:#eef4f1;border:1px solid #d4e2da;border-radius:10px">` +
		`<tr><td align="center" style="padding:18px 20px;font-family:ui-monospace,SFMono-Regular,Menlo,Monaco,Consolas,monospace;font-variant-numeric:tabular-nums;font-size:36px;line-height:44px;font-weight:700;letter-spacing:6px;color:#11181c">` + esc + `</td></tr>` +
		`</table></td></tr>`
}

func emailPrimaryButtonRowHTML(href, label string) string {
	return `<tr><td style="padding-bottom:24px">` +
		`<a href="` + html.EscapeString(href) + `" style="display:inline-block;background:#275d45;color:#ffffff;font-size:15px;font-weight:600;text-decoration:none;padding:12px 24px;border-radius:8px">` +
		html.EscapeString(label) + `</a></td></tr>`
}

func domainFromBaseURL(base string) string {
	u, err := url.Parse(strings.TrimSpace(base))
	if err == nil && u.Host != "" {
		return u.Host
	}
	trimmed := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(base), "https://"), "http://")
	trimmed, _, _ = strings.Cut(trimmed, "/")
	return trimmed
}

// FormatEmailExpiry formats a PocketBase UTC timestamp ("2006-01-02 15:04:05.000Z")
// or RFC3339 string into a human-readable UTC date such as "December 14, 2026 (06:18 UTC)".
func FormatEmailExpiry(raw string) string {
	raw = strings.TrimSpace(raw)
	for _, layout := range []string{
		"2006-01-02 15:04:05.000Z",
		"2006-01-02 15:04:05Z",
		time.RFC3339Nano,
		time.RFC3339,
	} {
		if t, err := time.Parse(layout, raw); err == nil {
			return t.UTC().Format("January 2, 2006 (15:04 UTC)")
		}
	}
	return raw
}

// WaitlistCodeEmail builds the standardized verification code email for joining
// the Drop Beta waitlist. It intentionally omits any withdrawal link so users
// never click a competing action when trying to verify their email; unverified
// requests expire automatically and are never added to the waitlist.
func WaitlistCodeEmail(base, code string) (subject, body, plain string) {
	domain := domainFromBaseURL(base)
	subject = code + " is your Drop waitlist verification code"
	rows := `<tr><td style="font-size:21px;line-height:28px;font-weight:700;letter-spacing:-0.3px;color:#11181c;padding-bottom:10px">Confirm your email for the waitlist</td></tr>` +
		`<tr><td style="font-size:15px;line-height:23px;color:#2c3631;padding-bottom:22px">Go back to the PocketContext Drop page and enter this 6-digit code to finish joining the Drop Beta waitlist:</td></tr>` +
		emailCodeBoxRowHTML(code) +
		`<tr><td style="font-size:14px;line-height:21px;color:#5c6862;padding-bottom:14px">This code expires in <strong style="color:#11181c">` + waitlistCodeExpiryLabel + `</strong>.</td></tr>` +
		`<tr><td style="font-size:13px;line-height:20px;color:#5c6862">Didn&#39;t request to join the waitlist? You can safely ignore this email &mdash; your address will not be added unless this code is entered.</td></tr>`
	body = renderDropEmailHTML(emailCard{
		beta:          true,
		bodyRowsHTML:  rows,
		footerDomain:  domain,
		footerNoteRaw: `You received this email because someone requested to join the Drop Beta waitlist with this address.`,
	})
	plain = code + "\n\n" +
		"is your Drop waitlist verification code.\n\n" +
		"Go back to the PocketContext Drop page and enter this 6-digit code to finish joining the Drop Beta waitlist.\n" +
		"This code expires in " + waitlistCodeExpiryLabel + ".\n\n" +
		"Didn't request to join the waitlist? You can safely ignore this email — your address will not be added unless this code is entered.\n\n" +
		"PocketContext Drop\n"
	return subject, body, plain
}

// WaitlistInviteEmail builds the standardized Drop Beta waitlist invitation email.
func WaitlistInviteEmail(base, email, signInURL, expiresAt, leaveURL string) (subject, body, plain string) {
	domain := domainFromBaseURL(base)
	expiry := FormatEmailExpiry(expiresAt)
	subject = "You’re invited to PocketContext Drop Beta"
	rows := `<tr><td style="font-size:21px;line-height:28px;font-weight:700;letter-spacing:-0.3px;color:#11181c;padding-bottom:10px">Your spot in Drop Beta is ready</td></tr>` +
		`<tr><td style="font-size:15px;line-height:23px;color:#2c3631;padding-bottom:22px">Good news &mdash; you&#39;ve been invited to PocketContext Drop Beta with <strong style="color:#11181c">` + html.EscapeString(email) + `</strong>.</td></tr>` +
		emailPrimaryButtonRowHTML(signInURL, "Accept invitation & sign in") +
		`<tr><td style="padding-bottom:20px"><table role="presentation" width="100%" cellpadding="0" cellspacing="0" style="background:#f6f8f7;border:1px solid #e3e8e5;border-radius:10px"><tr><td style="padding:14px 16px;font-size:13.5px;line-height:21px;color:#2c3631">` +
		`<div style="font-weight:600;color:#11181c;padding-bottom:6px">What happens next</div>` +
		`<div>1. Review and accept the Beta Terms of Service.</div>` +
		`<div>2. We&#39;ll send a 6-digit sign-in code to this email address.</div>` +
		`<div>3. Enter the code and start launching your apps.</div>` +
		`</td></tr></table></td></tr>` +
		`<tr><td style="font-size:13.5px;line-height:20px;color:#5c6862">This invitation stays open until <strong style="color:#11181c">` + html.EscapeString(expiry) + `</strong>.</td></tr>`
	footerNote := ""
	if leaveURL != "" {
		footerNote = `No longer interested? <a href="` + html.EscapeString(leaveURL) + `" style="color:#5c6862;text-decoration:underline">Decline this invitation and leave the waitlist</a>.`
	}
	body = renderDropEmailHTML(emailCard{
		beta:          true,
		bodyRowsHTML:  rows,
		footerDomain:  domain,
		footerNoteRaw: footerNote,
	})
	plain = "Your spot in Drop Beta is ready.\n\n" +
		"Good news — you've been invited to PocketContext Drop Beta with " + email + ".\n\n" +
		"Accept your invitation and sign in:\n" + signInURL + "\n\n" +
		"What happens next:\n" +
		"1. Review and accept the Beta Terms of Service.\n" +
		"2. We'll send a 6-digit sign-in code to this email address.\n" +
		"3. Enter the code and start launching your apps.\n\n" +
		"This invitation stays open until " + expiry + ".\n"
	if leaveURL != "" {
		plain += "\nNo longer interested? Decline this invitation and leave the waitlist:\n" + leaveURL + "\n"
	}
	plain += "\nPocketContext Drop\n"
	return subject, body, plain
}

// AdminInviteEmail builds the standardized direct administrator invitation email.
func AdminInviteEmail(base, email, signInURL, expiresAt string) (subject, body, plain string) {
	domain := domainFromBaseURL(base)
	expiry := FormatEmailExpiry(expiresAt)
	subject = "You’re invited to administer PocketContext Drop"
	rows := `<tr><td style="font-size:21px;line-height:28px;font-weight:700;letter-spacing:-0.3px;color:#11181c;padding-bottom:10px">Administrator invitation</td></tr>` +
		`<tr><td style="font-size:15px;line-height:23px;color:#2c3631;padding-bottom:22px">You have been invited to administer PocketContext Drop with <strong style="color:#11181c">` + html.EscapeString(email) + `</strong>.</td></tr>` +
		emailPrimaryButtonRowHTML(signInURL, "Sign in to Drop") +
		`<tr><td style="font-size:13.5px;line-height:20px;color:#5c6862">We&#39;ll email a 6-digit sign-in code when you open the link. This invitation expires <strong style="color:#11181c">` + html.EscapeString(expiry) + `</strong>.</td></tr>`
	body = renderDropEmailHTML(emailCard{
		beta:         false,
		bodyRowsHTML: rows,
		footerDomain: domain,
	})
	plain = "You have been invited to administer PocketContext Drop with " + email + ".\n\n" +
		"Sign in to Drop:\n" + signInURL + "\n\n" +
		"We'll email a 6-digit sign-in code when you open the link. This invitation expires " + expiry + ".\n\n" +
		"PocketContext Drop\n"
	return subject, body, plain
}

// AccessRestoredEmail builds the standardized account restoration email.
func AccessRestoredEmail(base string) (subject, body, plain string) {
	domain := domainFromBaseURL(base)
	signInURL := strings.TrimRight(base, "/") + "/"
	subject = "Your PocketContext Drop access is restored"
	rows := `<tr><td style="font-size:21px;line-height:28px;font-weight:700;letter-spacing:-0.3px;color:#11181c;padding-bottom:10px">Your access has been restored</td></tr>` +
		`<tr><td style="font-size:15px;line-height:23px;color:#2c3631;padding-bottom:22px">Your PocketContext Drop account is active again. You can sign back in with your email address whenever you&#39;re ready.</td></tr>` +
		emailPrimaryButtonRowHTML(signInURL, "Sign in to Drop") +
		`<tr><td style="font-size:13.5px;line-height:20px;color:#5c6862">When you click above, we&#39;ll send a fresh 6-digit sign-in code to verify it&#39;s you.</td></tr>`
	body = renderDropEmailHTML(emailCard{
		beta:         false,
		bodyRowsHTML: rows,
		footerDomain: domain,
	})
	plain = "Your PocketContext Drop account is active again.\n\n" +
		"Sign in to Drop:\n" + signInURL + "\n\n" +
		"When you open the link, we'll send a fresh 6-digit sign-in code to verify it's you.\n\n" +
		"PocketContext Drop\n"
	return subject, body, plain
}

// AppSignInCodeEmail builds the standardized fallback email sign-in code for
// hosted guest applications delivered via node host services.
func AppSignInCodeEmail(code string) (subject, body, plain string) {
	subject = code + " is your app sign-in code"
	rows := `<tr><td style="font-size:21px;line-height:28px;font-weight:700;letter-spacing:-0.3px;color:#11181c;padding-bottom:10px">Your app sign-in code</td></tr>` +
		`<tr><td style="font-size:15px;line-height:23px;color:#2c3631;padding-bottom:22px">Return to your app tab and enter this 6-digit code to sign in:</td></tr>` +
		emailCodeBoxRowHTML(code) +
		`<tr><td style="font-size:13px;line-height:20px;color:#5c6862">Never share this code. If you didn&#39;t request it, you can safely ignore this email.</td></tr>`
	body = renderDropEmailHTML(emailCard{
		beta:         false,
		bodyRowsHTML: rows,
		footerLabel:  "Hosted app email sign-in",
	})
	plain = code + "\n\n" +
		"is your app sign-in code.\n\n" +
		"Return to your app tab and enter this 6-digit code to sign in.\n" +
		"Never share this code. If you didn't request it, you can safely ignore this email.\n\n" +
		"PocketContext Drop\n"
	return subject, body, plain
}

// WithdrawalConfirmationEmail builds the branded statutory contract withdrawal
// confirmation email (§ 356a BGB) with matching HTML and plain-text parts.
func WithdrawalConfirmationEmail(base, recipient, orderID, refundID string, refundedCents, at int64) (subject, body, plain string) {
	domain := domainFromBaseURL(base)
	ts := time.Unix(at, 0).UTC().Format(time.RFC3339)
	eur := fmt.Sprintf("€%.2f", float64(refundedCents)/100.0)
	subject = "Confirmation of your PocketContext Drop withdrawal"
	rows := `<tr><td style="font-size:21px;line-height:28px;font-weight:700;letter-spacing:-0.3px;color:#11181c;padding-bottom:10px">Contract withdrawal confirmed</td></tr>` +
		`<tr><td style="font-size:15px;line-height:23px;color:#2c3631;padding-bottom:20px">We confirm receipt of your statutory contract withdrawal (§ 356a BGB).</td></tr>` +
		`<tr><td style="padding-bottom:20px"><table role="presentation" width="100%" cellpadding="0" cellspacing="0" style="background:#f6f8f7;border:1px solid #e3e8e5;border-radius:10px"><tr><td style="padding:14px 16px;font-size:13.5px;line-height:22px;color:#2c3631">` +
		`<div><span style="color:#5c6862">Received at (UTC):</span> <strong style="color:#11181c">` + html.EscapeString(ts) + `</strong></div>` +
		`<div><span style="color:#5c6862">Account:</span> <strong style="color:#11181c">` + html.EscapeString(recipient) + `</strong></div>` +
		`<div><span style="color:#5c6862">Order ID:</span> <code style="font-family:ui-monospace,SFMono-Regular,Menlo,Monaco,Consolas,monospace;color:#11181c">` + html.EscapeString(orderID) + `</code></div>` +
		`<div><span style="color:#5c6862">Refund reference:</span> <code style="font-family:ui-monospace,SFMono-Regular,Menlo,Monaco,Consolas,monospace;color:#11181c">` + html.EscapeString(refundID) + `</code></div>` +
		`<div><span style="color:#5c6862">Refund amount (unused credits):</span> <strong style="color:#11181c">` + html.EscapeString(eur) + `</strong></div>` +
		`</td></tr></table></td></tr>` +
		`<tr><td style="font-size:13.5px;line-height:21px;color:#5c6862">The refund has been submitted to Polar (Merchant of Record) and will be returned to your original payment method. Your PocketContext Drop credit balance will update automatically once Polar confirms the refund.</td></tr>`
	body = renderDropEmailHTML(emailCard{
		beta:         false,
		bodyRowsHTML: rows,
		footerDomain: domain,
		footerLabel:  "Billing & withdrawal receipt",
	})
	plain = fmt.Sprintf(
		"We confirm receipt of your statutory contract withdrawal (§ 356a BGB).\n\n"+
			"Received at (UTC): %s\n"+
			"Account: %s\n"+
			"Order ID: %s\n"+
			"Refund reference: %s\n"+
			"Refund amount (unused credits): %s\n\n"+
			"The refund has been submitted to Polar (Merchant of Record) and will be returned to your original payment method. "+
			"Your PocketContext Drop credit balance will update automatically once Polar confirms the refund.",
		ts, recipient, orderID, refundID, eur,
	)
	return subject, body, plain
}

// SupportReplyEmail builds the transactional notification email sent to a
// customer when an admin or support agent posts a public reply on their ticket
// (only when the ticket has notify_email enabled).
func SupportReplyEmail(base, ticketID, ticketSubject, replyPreview string) (subject, body, plain string) {
	domain := domainFromBaseURL(base)
	ticketURL := strings.TrimRight(base, "/") + "/#/support/" + url.PathEscape(ticketID)
	cleanSubject := strings.TrimSpace(ticketSubject)
	if len(cleanSubject) > 120 {
		cleanSubject = strings.TrimSpace(cleanSubject[:120]) + "…"
	}
	cleanPreview := strings.TrimSpace(replyPreview)
	if len(cleanPreview) > 280 {
		cleanPreview = strings.TrimSpace(cleanPreview[:280]) + "…"
	}
	subject = "New reply on your Drop support ticket: " + cleanSubject
	previewRow := ""
	if cleanPreview != "" {
		previewRow = `<tr><td style="padding-bottom:20px"><table role="presentation" width="100%" cellpadding="0" cellspacing="0" style="background:#f6f8f7;border:1px solid #e3e8e5;border-radius:10px"><tr><td style="padding:14px 16px;font-size:14px;line-height:21px;color:#2c3631;white-space:pre-line">` +
			html.EscapeString(cleanPreview) + `</td></tr></table></td></tr>`
	}
	rows := `<tr><td style="font-size:21px;line-height:28px;font-weight:700;letter-spacing:-0.3px;color:#11181c;padding-bottom:10px">New reply on your support ticket</td></tr>` +
		`<tr><td style="font-size:15px;line-height:23px;color:#2c3631;padding-bottom:16px">There is a new reply on <strong style="color:#11181c">` + html.EscapeString(cleanSubject) + `</strong>.</td></tr>` +
		previewRow +
		emailPrimaryButtonRowHTML(ticketURL, "View ticket in Drop") +
		`<tr><td style="font-size:13px;line-height:20px;color:#5c6862">You can turn off email updates for this ticket at any time from the ticket page in Drop.</td></tr>`
	body = renderDropEmailHTML(emailCard{
		beta:         false,
		bodyRowsHTML: rows,
		footerDomain: domain,
		footerLabel:  "Support notification",
	})
	plain = "There is a new reply on your PocketContext Drop support ticket: " + cleanSubject + "\n\n"
	if cleanPreview != "" {
		plain += cleanPreview + "\n\n"
	}
	plain += "View and reply in Drop:\n" + ticketURL + "\n\n" +
		"You can turn off email updates for this ticket at any time on the ticket page.\n\n" +
		"PocketContext Drop\n"
	return subject, body, plain
}
