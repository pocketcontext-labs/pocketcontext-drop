package droppolicy

import (
	"regexp"
	"strings"
	"testing"

	"github.com/pocketcontext-labs/pocketcontext-core/appserver"
)

func TestSignInCodeEmail(t *testing.T) {
	link := "https://drop.example.test/#/login?otp=12345678901234567890123456789012&otpId=abc123"
	subject, body, plain := signInCodeEmail(appserver.OTPCodeEmail{Code: "123456", Link: link, Domain: "drop.example.test"})
	if subject != "123456 is your Drop sign-in code" {
		t.Fatalf("subject %q", subject)
	}
	// The code stands alone as plain digits, outside any link, for Gmail's Copy
	// code card and iOS autofill.
	if !regexp.MustCompile(`<td[^>]*>123456</td>`).MatchString(body) {
		t.Fatal("the code is not a standalone line")
	}
	if regexp.MustCompile(`<a[^>]*>[^<]*123456`).MatchString(body) {
		t.Fatal("the code sits inside a link")
	}
	if strings.Contains(body, link) || strings.Contains(plain, link) {
		t.Fatal("sign-in email should keep one clear action (code only) without a competing login link")
	}
	for _, want := range []string{
		`src="cid:drop-logo.png"`,
		"Your Drop sign-in code",
		"Return to your PocketContext Drop tab",
		"15 minutes",
		`anywhere other than <a href="https://drop.example.test"`,
		"safely ignore this email",
		"#11181c",
		"#275d45",
		"#e6f1eb",
		"PocketContext Drop",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("HTML misses %q", want)
		}
	}
	if len(EmailLogoPNG) < 8 || string(EmailLogoPNG[:4]) != "\x89PNG" {
		t.Fatal("embedded EmailLogoPNG is missing or not a valid PNG")
	}
	if !strings.HasPrefix(plain, "123456\n\nis your Drop sign-in code.\n") {
		t.Fatalf("plain text part:\n%s", plain)
	}
	order := []string{"sign-in code.", "Return to your PocketContext Drop tab", "15 minutes", "Never share", "ignore this email", "\nPocketContext Drop\n"}
	last := -1
	for _, part := range order {
		i := strings.Index(plain, part)
		if i <= last {
			t.Fatalf("plain text order at %q", part)
		}
		last = i
	}
}

func TestWaitlistAndAccountEmails(t *testing.T) {
	const base = "https://drop.example.test"
	const expires = "2026-12-14 06:18:49.012Z"
	const wantExpiry = "December 14, 2026 (06:18 UTC)"

	if got := FormatEmailExpiry(expires); got != wantExpiry {
		t.Fatalf("FormatEmailExpiry(%q) = %q, want %q", expires, got, wantExpiry)
	}

	// Waitlist verification code: prominent standalone code, no competing leave link.
	subj, htmlBody, plain := WaitlistCodeEmail(base, "897726")
	if subj != "897726 is your Drop waitlist verification code" {
		t.Fatalf("waitlist code subject %q", subj)
	}
	if !regexp.MustCompile(`<td[^>]*>897726</td>`).MatchString(htmlBody) {
		t.Fatal("waitlist code is not standalone")
	}
	if strings.Contains(htmlBody, "waitlist/leave") || strings.Contains(plain, "waitlist/leave") {
		t.Fatal("waitlist verification code email must not include a competing leave link")
	}
	if !strings.HasPrefix(plain, "897726\n\nis your Drop waitlist verification code.\n") {
		t.Fatalf("waitlist code plain:\n%s", plain)
	}

	// Waitlist invite: primary CTA, next steps, human expiry, quiet footer leave link.
	inviteURL := base + "/#/invite?email=alex%40example.test"
	leaveURL := base + "/#/waitlist/leave?token=tok123"
	subj, htmlBody, plain = WaitlistInviteEmail(base, "alex@example.test", inviteURL, expires, leaveURL)
	if subj != "You’re invited to PocketContext Drop Beta" {
		t.Fatalf("invite subject %q", subj)
	}
	for _, want := range []string{
		"Your spot in Drop Beta is ready",
		"Accept invitation &amp; sign in",
		"What happens next",
		wantExpiry,
		"Decline this invitation and leave the waitlist",
		leaveURL,
	} {
		if !strings.Contains(htmlBody, want) {
			t.Errorf("invite HTML misses %q", want)
		}
	}
	if strings.Contains(htmlBody, "06:18:49.012Z") || strings.Contains(plain, "06:18:49.012Z") {
		t.Fatal("invite email leaked raw ISO timestamp")
	}
	if !strings.Contains(plain, inviteURL) || !strings.Contains(plain, leaveURL) || !strings.Contains(plain, wantExpiry) {
		t.Fatalf("invite plain:\n%s", plain)
	}

	// Direct admin invite.
	subj, htmlBody, plain = AdminInviteEmail(base, "admin@example.test", inviteURL, expires)
	if subj != "You’re invited to administer PocketContext Drop" {
		t.Fatalf("admin invite subject %q", subj)
	}
	if !strings.Contains(htmlBody, "Administrator invitation") || !strings.Contains(htmlBody, wantExpiry) || !strings.Contains(plain, inviteURL) {
		t.Fatalf("admin invite content invalid")
	}

	// Access restored.
	subj, htmlBody, plain = AccessRestoredEmail(base)
	if subj != "Your PocketContext Drop access is restored" {
		t.Fatalf("restore subject %q", subj)
	}
	if !strings.Contains(htmlBody, "Your access has been restored") || !strings.Contains(htmlBody, base+"/") || !strings.Contains(plain, base+"/") {
		t.Fatalf("restore content invalid")
	}

	// Hosted app fallback sign-in code (uses "app", never "workspace").
	subj, htmlBody, plain = AppSignInCodeEmail("482910")
	if subj != "482910 is your app sign-in code" {
		t.Fatalf("app code subject %q", subj)
	}
	if !regexp.MustCompile(`<td[^>]*>482910</td>`).MatchString(htmlBody) {
		t.Fatal("app code is not standalone")
	}
	if strings.Contains(strings.ToLower(subj+htmlBody+plain), "workspace") {
		t.Fatal("app sign-in email must use app terminology, not workspace")
	}

	// Statutory withdrawal confirmation (§ 356a BGB).
	subj, htmlBody, plain = WithdrawalConfirmationEmail(base, "alex@example.test", "ord_123", "ref_456", 500, 1733788800)
	if subj != "Confirmation of your PocketContext Drop withdrawal" {
		t.Fatalf("withdrawal subject %q", subj)
	}
	for _, want := range []string{`src="cid:drop-logo.png"`, "Contract withdrawal confirmed", "ord_123", "ref_456", "€5.00", "#275d45"} {
		if !strings.Contains(htmlBody, want) {
			t.Errorf("withdrawal HTML misses %q", want)
		}
	}
	if !strings.Contains(plain, "§ 356a BGB") || !strings.Contains(plain, "ord_123") || !strings.Contains(plain, "€5.00") {
		t.Fatalf("withdrawal plain invalid:\n%s", plain)
	}
}
