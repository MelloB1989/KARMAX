package safety

import (
	"fmt"
	"testing"
)

// ordinary are facts people keep that look a little like credentials. Masking
// one would make memory wrong, and nobody would know what it had said.
var ordinary = []string{
	// Postal codes, streets, phones.
	"The office is at 12 MG Road, Bengaluru, PIN: 560034.",
	"His address PIN is 560034.",
	"PIN code 560034 is served by the depot.",
	"The PIN code is 560034, near the depot.",
	"ZIP: 94107-1234, second floor.",
	"Call +91 98450 12345 about it.",
	"The desk phone is 022-2345-6789.",
	"His number is 9845012345 now.",
	// Orders, invoices, parcels, flights, tickets.
	"Order 403-8812345-9912345 ships Friday.",
	"Order number: 4038812345 was refunded.",
	"invoice INV-2026-000482913 is paid",
	"The invoice code is 2026-0042.",
	"Tracking number 1Z999AA10123456784 is with the courier.",
	"AWB: 12345678901, out for delivery.",
	"Flight AI 2803 lands at 21:40; PNR is QX7T2M.",
	"Booking reference: HMK4T9XZ2P.",
	"Ticket code: 48291 for the July meetup.",
	"GSTIN 29ABCDE1234F1Z5 goes on the bill.",
	// Codes that are not one-time codes.
	"5003 is the error code the gateway returns.",
	"1042 is the order code for the lamp.",
	"4829 is your seat code for the show.",
	"The error code is 50312 when the disk is full.",
	"Security code 2048 of the building act applies.",
	"The verification code path was rewritten in 2026.",
	"OTP 2026-12-24 rollout is postponed.",
	"The login code moved to auth/session.go in March.",
	"PIN 14 drives the relay, and pin: 27 the lamp.",
	// Ids.
	"UUID 550e8400-e29b-41d4-a716-446655440000",
	"token: 550e8400-e29b-41d4-a716-446655440000 is the row's token column.",
	"idempotency_key=550e8400-e29b-41d4-a716-446655440000 on the retry",
	"idempotency_key=order_20260114_77 was used twice.",
	"dedupe_key: 3EB0C767D26A8B4C5F1E9A7D3B came in twice.",
	"cache_key: user2024profile is what the API reads.",
	"primary_key: customer_id2 on the orders table.",
	"sort key: created_at2 and partition_key: tenant_region_01",
	"The roadmap sheet is 1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms.",
	"https://docs.google.com/spreadsheets/d/1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms/edit",
	"Deployed as dpl_5WJWYSyB7BvgTj3EuwF37WMRg9A4 on Tuesday.",
	"Calendar event 7Hq2kP9xLm4TbN8wYc3RsJ6DfG1aQe5Zv moved.",
	"The space is spaces/AAQAxYz1234 and the thread 0a1b2c3d4e5f.",
	"The contract token: 0xdAC17F958D2ee523a2206206994597C13D831ec7 is on mainnet.",
	"Instance i-0abc123def4567890 in ap-south-1 was stopped.",
	// Commits, images, versions, models.
	"commit 90f3cf8a fixes it",
	"fixed in commit 3ce9145c2b7f0a1d4e5f60718293a4b5c6d7e8f9",
	"image sha256:9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08",
	"The model is claude-sonnet-5-6 and the fallback gpt-4o-2024-08-06.",
	"Runs on Qwen2.5-Coder-32B-Instruct-AWQ, 4-bit.",
	"Upgrade to v1.26.0-rc.2+build20261224 first.",
	// Tokens, secrets, keys and passwords as things people talk about.
	"The project token is ERC20-compatible.",
	"Our token is KSTRL2026 on the test exchange.",
	"The token: 128000 of context, 8192 of output.",
	"next_page_token: page2of10results",
	"secret: launch2027plan is the codename",
	"The secret is starting early.",
	"The API key lives in .env, do not commit it.",
	"The API key is rotated every 90 days.",
	"The API key: see 1Password, vault Engineering2026.",
	"private key: held by the bank's HSM-2000 unit",
	"The access key is kept at desk 14B-second-floor.",
	"password: managed by 1Password for the whole team",
	"Password: rotated monthly, says the policy.",
	"The password is 12 characters or more.",
	"The password was changed on 2026-12-01.",
	"DATABASE_URL=postgres://app:$DB_PASSWORD@db.example.com/main",
	"SORT_KEY=customer_region_2026 and CACHE_KEY=v2_profile_2026",
	"the basic enterprise-plan-2026-q1 costs more",
	"sk-learn-pipeline-notes-2026 is the notebook",
	"gl_transaction_history and gl_balance_2026_report are the ledger tables",
	"https://example.com/list?page_token=2026-12-24&key=PROJ-1234567",
	"https://example.com/design?tokens=colour2026palette",
	// Prices, dates, amounts.
	"The deal is 2 lakh for 6 reports over 3 months.",
	"It costs $1,299.00, or 1,08,000 rupees.",
	"Rent is 45000 from 2027-01-01, due on the 5th.",
	"Meet at 2026-12-24T18:30:00+05:30 in room 4821.",
	"The card ending 4821 expires 11/29.",
	// passwords as things people talk about
	"The password is base64-encoded in the config table.",
	"The password is 8-16 characters long.",
	"The password was SHA256-hashed before the import.",
	"The password is iPhone-only, Android uses a passkey.",
	"Password: pending, Omar will send it.",
	"Password: unchanged since March, says Priya.",
	"Password: biometric, no typing needed.",
	"The passcode is 6-digit on the new lock.",
	"Password: none needed on the guest network.",
	"The password is Priya's to choose.",
	// codes and pins that are not login codes
	"The login code is 2400 lines long.",
	"The authentication code was 1200 lines and is now 900.",
	"The connector pin is 1234 on the schematic.",
	"The bank PIN: 560001 branch is the main one.",
	"The verification code is 45000 lines of Rust.",
	"6200 is the login code count for Tuesday.",
	// urls and images
	"The image is docker://alpine:3.19@sha256:9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08",
	"https://example.com/settings?show_password=disabled",
	"https://example.com/login?reset_password=required",
	"https://example.com/calendar?sig=kestrel-team",
	"https://example.com/items?key=SKU-88213-BLUE-2026",
	"git remote is ssh://git:22@code.example.com/app.git",
	// named values
	"token: kestrel-v2-2026-q1 is the design token set.",
	"The secret: Diwali2026 surprise party for Meera.",
	"credential: AWS-SAA-C03-2026 passed in May.",
	"MODEL_KEY=llama3-70b-8192 in the config.",
	"The license key: Windows11-Pro-2026 edition.",
	"token: B12-F7-2026-09 for the clinic queue.",
	"api_key: header X-Api-Key-V2 is what the gateway wants.",
	"The access key: Locker42-Row7-B2 at the gym.",
	"secret: Room-14B-7F2-East for the offsite.",
	"The token: MacBookPro16-M4-2026 asset tag.",
	// plain facts
	"Aadhaar 1234 5678 9012 is on the form.",
	"PAN ABCDE1234F belongs to the company.",
	"IFSC HDFC0001234, account 50100123456789.",
	"ISBN 978-0-13-468599-1 is on the shelf.",
	"The MAC address is 3C:22:FB:9A:7D:01.",
	"IMEI 356938035643809 is the old phone.",
	"Train 12627 Karnataka Express, PNR 4521876390, coach B2 seat 41.",
	"Blood group is O+, HbA1c 5.6, vitamin D 21.3 ng/mL.",
	// Values with a symbol that are still not passwords.
	"password: priya.r2@example.com is the login, not the password",
	"password=react@18.2.0-rc1 broke the build",
	"password: @priya_2026 knows it",
	"https://example.com/form?reset_password=required&step=2of3",
	"password: 12+chars,1digit is the rule",
	"password=hash(input,12)&salt",
	"postgres://user:password@localhost:5432/app is the example in the docs",
	"token=${{secrets.DEPLOY_2026}} in the workflow",
	"next_page_token: q7Rk2ZpX9vLm" + "4TbN8wYc3HsJ is where the list goes on.",
	"PUBLIC_KEY=q7Rk2ZpX9vLm" + "4TbN8wYc3HsJ is in the app.",
}

func TestOrdinaryTextIsLeftAlone(t *testing.T) {
	if len(ordinary) < 60 {
		t.Fatalf("only %d", len(ordinary))
	}
	for _, s := range ordinary {
		if got := Mask(s); got != s {
			t.Errorf("%v\n  %q\n  %q", Secrets(s), s, got)
		}
	}
}

func TestACommonWordInTheEnvironmentIsNotASecret(t *testing.T) {
	f := NewFilter(knownFromEnv([]string{"DB_PASSWORD=postgres", "ADMIN_PASSWORD=administrator", "SORT_KEY=customer_region_id", "S3_KEY=reports-2026-december"})...)
	for _, s := range []string{"The team moved from MySQL to postgres.", "Priya is the administrator.", "It sorts by customer_region_id.", "See reports-2026-december."} {
		if got := f.Mask(s); got != s {
			t.Errorf("%q became %q", s, got)
		}
	}
}

// What only looks random may be an id, so it is told of and never masked.
func TestALongRandomStringIsReportedNotMasked(t *testing.T) {
	for _, s := range []string{"he pasted " + mixed32 + " in the chat", "and " + mixed40 + " goes with it"} {
		if got := Mask(s); got != s || len(Secrets(s)) != 0 {
			t.Errorf("%q became %q", s, got)
		}
		if len(Suspected(s)) != 1 {
			t.Errorf("%q is not reported", s)
		}
	}
	if len(Suspected("fixed in commit 3ce9145c2b7f0a1d4e5f60718293a4b5c6d7e8f9")) > 0 || len(Suspected("ghp_"+mixed32)) > 0 {
		t.Error("reported a hash, or what is masked anyway")
	}
}

// Every sentence here is ordinary: the words that name credentials beside the
// numbers, codes, units, versions, names and addresses people write.
func TestAThousandOrdinarySentencesAreLeftAlone(t *testing.T) {
	names := []string{"password", "Password", "passcode", "PIN", "pin", "login code", "verification code", "OTP", "token", "Token",
		"secret", "API key", "access key", "api_key", "session token", "credential", "private key", "signing key"}
	values := []string{"8-16", "2400", "560034", "6-digit", "12+characters", "2026-12-24", "24/12/2026", "18:30-19:00", "v1.26.0-rc.2",
		"3.19.4", "SHA256-hashed", "base64-encoded", "128000", "45.5%", "$1,299.00/month", "10,000+users", "ISO-27001:2022",
		"RSA-4096", "AES-256-GCM", "Ed25519", "iPhone15Pro-only", "MacBookPro16-M4-2026", "Windows11-Pro", "SKU-88213-BLUE-2026",
		"INV-2026-000482913", "QX7T2M", "Room-14B-7F2-East", "ap-south-1b", "t3.large", "Q3-2026", "R&D-2026", "kestrel-v2-2026-q1",
		"llama3-70b-8192", "customer_region_2026", "GetUserV2ByEmail", "auth/session2.go:214", "https://example.com/reset?step=2",
		"api2.example.com:8443", "ops2@example.com", "docker://alpine:3.19@sha256:" + hex64, "sha256:" + hex64,
		"550e8400-e29b-41d4-a716-446655440000", "3ce9145c2b7f", "0xdAC17F958D2ee523a2206206994597C13D831ec7",
		"i-0abc123def4567890", "w_01JGQ7ZK3M8N4P5R6S7T8V9W0X", "$DB_PASSWORD", "AWS_REGION_2", "pending", "unchanged", "Priya's"}
	forms := []string{"The %s is %s.", "%s: %s", "%s=%s in the config", "The %s was %s until March.", "%q: %q,", "the %s = `%s`, says Omar"}
	n := 0
	for i, name := range names {
		for j, v := range values {
			for k := range 2 {
				s := fmt.Sprintf(forms[(i+j+3*k)%len(forms)], name, v)
				n++
				if got := Mask(s); got != s {
					t.Errorf("%v\n  %q\n  %q", Secrets(s), s, got)
				}
			}
		}
	}
	for j, v := range values {
		for _, form := range []string{"https://example.com/p?key=%s&page=2", "https://example.com/p?show_password=%s", "bearer %s of news", "Basic %s plan"} {
			n++
			if s := fmt.Sprintf(form, v); Mask(s) != s {
				t.Errorf("%d: %q became %q", j, s, Mask(s))
			}
		}
	}
	if n < 1000 {
		t.Fatalf("only %d", n)
	}
}
