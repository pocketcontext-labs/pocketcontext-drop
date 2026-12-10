package droppolicy

import (
	"html"

	"github.com/pocketcontext-labs/pocketcontext-core/appserver"
)

// signInCodeEmail is Drop's hosted sign-in email. The code comes first in the
// subject with the word "code", and stands alone as plain digits outside any
// link in the body, so Gmail offers its Copy code card and iOS suggests it
// above the keyboard of the reader's code field. Showing only the code gives
// every user (browser and installed home-screen app alike) one clear action
// without opening a second tab or an extra confirmation click.
const otpExpiryLabel = "15 minutes"

func signInCodeEmail(m appserver.OTPCodeEmail) (subject, body, plain string) {
	domain := html.EscapeString(m.Domain)
	subject = m.Code + " is your Drop sign-in code"
	rows := `<tr><td style="font-size:21px;line-height:28px;font-weight:700;letter-spacing:-0.3px;color:#11181c;padding-bottom:10px">Your Drop sign-in code</td></tr>` +
		`<tr><td style="font-size:15px;line-height:23px;color:#2c3631;padding-bottom:22px">Return to your PocketContext Drop tab and enter this 6-digit code to finish signing in:</td></tr>` +
		emailCodeBoxRowHTML(m.Code) +
		`<tr><td style="font-size:14px;line-height:21px;color:#5c6862;padding-bottom:14px">This code expires in <strong style="color:#11181c">` + otpExpiryLabel + `</strong>.</td></tr>` +
		`<tr><td style="font-size:13px;line-height:20px;color:#5c6862">Never share this code or enter it anywhere other than <a href="https://` + domain + `" style="color:#275d45;text-decoration:underline">` + domain + `</a>. If you didn&#39;t try to sign in, you can safely ignore this email.</td></tr>`
	body = renderDropEmailHTML(emailCard{
		beta:          true,
		bodyRowsHTML:  rows,
		footerDomain:  m.Domain,
		footerNoteRaw: `You received this email for a sign-in request on ` + domain + `.`,
	})
	plain = m.Code + "\n\n" +
		"is your Drop sign-in code.\n\n" +
		"Return to your PocketContext Drop tab and enter this 6-digit code to finish signing in.\n" +
		"This code expires in " + otpExpiryLabel + ".\n\n" +
		"Never share this code or enter it anywhere other than " + m.Domain + ".\n" +
		"If you didn't try to sign in, you can safely ignore this email.\n\n" +
		"PocketContext Drop\n"
	return subject, body, plain
}
