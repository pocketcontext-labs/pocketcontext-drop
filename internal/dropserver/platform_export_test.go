package dropserver

import "ganigeorgiev.com/pocketbase/pocketbase/core"

var CurrentDNSForTest = currentDNS

// ForgetPlatformCredentialsForTest drops the decrypted credentials and puts
// back the environment's SMTP settings, as a restart would.
func ForgetPlatformCredentialsForTest(app core.App) {
	st := platformOf(app)
	st.mu.Lock()
	if st.baselineSet {
		app.Settings().SMTP, app.Settings().Meta.SenderAddress = st.baseSMTP, st.baseFrom
	}
	st.mu.Unlock()
	app.Store().Set(platformStoreKey, &platformState{})
}
