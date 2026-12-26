# Connect an email provider

Send a verification code from a generated shop, then reuse the same mailer for receipts or notifications. Choose the provider on the server. Your browser and mobile apps keep using the same SDK calls when you switch providers.

## Connect Resend

Use Forest v0.7.0. Verify a sending domain with [Resend](https://resend.com/docs/api-reference/emails/send-email). Put a sending API key in the server’s secret manager as `RESEND_API_KEY`. Replace the example address with a sender on that domain.

```bash
export FOREST_MAIL_PROVIDER=resend
export FOREST_MAIL_FROM="Forest Shop <accounts@shop.example>"
export FOREST_MAIL_TIMEOUT=15s
```

For SDK signup, complete the [shared session setup](/docs/sdks/shared-sessions) and [account mail setup](/docs/sdks/account-mail). Set `FOREST_SDK_SERVICES=1`, `FOREST_SDK_ACCOUNTS=sql` and a stable `FOREST_SESSION_NAMESPACE`. Choose `FOREST_SESSION_DRIVER=redis` or `sql`. Generate the encryption key **once** with `forest sdk auth mail-key`. Store it as `FOREST_ACCOUNT_MAIL_KEY` and share it across the replicas serving this application.

From the generated project, provision the auth tables during deployment and check the configuration before starting the server. Both CLI commands load the same mail and database settings as the application when SQL accounts are enabled.

```bash
forest sdk auth migrate
forest sdk auth check
go run ./cmd/forestapp
```

The configuration check opens the selected stores and validates the local mail settings. It sends no email. To check actual delivery, submit the signup form once with an address you control, open the message and enter the code on the verification screen. Sign in after verification. The generic response to signup protects account privacy, so a successful form submission alone cannot tell you whether the message arrived.

## Switch to Mailgun

Verify the sending domain in [Mailgun](https://documentation.mailgun.com/docs/mailgun/api-reference/send/mailgun/messages/post-v3--domain-name--messages). Store its sending key in `MAILGUN_API_KEY`. Match the domain to its [provisioned region](https://documentation.mailgun.com/docs/mailgun/api-reference/api-overview).

```bash
export FOREST_MAIL_PROVIDER=mailgun
export MAILGUN_DOMAIN=mg.shop.example
export MAILGUN_REGION=eu
export FOREST_MAIL_FROM="Forest Shop <accounts@mg.shop.example>"
```

Use `us`, `eu` or `au`. The default is `us`. Forest selects the API host for that region and posts a multipart message to the domain’s messages endpoint. Restart the processes that send mail after changing environment variables. Retain the existing encryption key so the workers can still read pending jobs.

## Choose a provider

Every row requires `FOREST_MAIL_FROM` and the indicated `FOREST_MAIL_PROVIDER`. Inject secrets only into trusted server and deployment processes. Use a verified sender, an authorized mailbox or the configured template sender as appropriate. Store raw credentials without `Bearer` or `Basic` prefixes.

| Provider setting | Required server secrets | Setup and routing |
| --- | --- | --- |
| `resend` | `RESEND_API_KEY` | Use a [Resend sending key](https://resend.com/docs/api-reference/emails/send-email) with access to the sender domain. |
| `mailgun` | `MAILGUN_API_KEY` | Set `MAILGUN_DOMAIN` and select the [Mailgun region](https://documentation.mailgun.com/docs/mailgun/api-reference/api-overview) with `MAILGUN_REGION`. |
| `postmark` | `POSTMARK_SERVER_TOKEN` | Use the [server token](https://postmarkapp.com/developer/api/email-api) associated with the verified sender. |
| `sendgrid` | `SENDGRID_API_KEY` | Grant [Mail Send](https://www.twilio.com/docs/sendgrid/api-reference/mail-send/mail-send). Set `SENDGRID_REGION=eu` for an EU regional subuser. Otherwise the default is global. |
| `ses` | `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY` and `AWS_SESSION_TOKEN` for temporary credentials | Set `AWS_REGION` or `AWS_DEFAULT_REGION`. Use [SES v2 SendEmail](https://docs.aws.amazon.com/ses/latest/APIReference-V2/API_SendEmail.html) with a sender identity in the [same AWS region](https://docs.aws.amazon.com/ses/latest/dg/regions.html). |
| `brevo` | `BREVO_API_KEY` | Use the [transactional email API](https://developers.brevo.com/reference/send-transac-email) key. |
| `mailjet` | `MAILJET_API_KEY` and `MAILJET_SECRET_KEY` | The [Send API v3.1](https://dev.mailjet.com/email/guides/send-api-v31/) uses both credentials. Set `MAILJET_REGION=us` for US-hosted accounts. The default is `eu`. |
| `sparkpost` | `SPARKPOST_API_KEY` | Grant permission to create [transmissions](https://developers.sparkpost.com/api/transmissions/). Set `SPARKPOST_REGION=eu` for Europe. The default is `us`. |
| `mailersend` | `MAILERSEND_API_KEY` | Use an [email API token](https://developers.mailersend.com/api/v1/email.html). Check plan permissions before using custom headers. |
| `smtp2go` | `SMTP2GO_API_KEY` | Use the [standard email HTTP API](https://developers.smtp2go.com/reference/send-standard-email). For SMTP relay credentials, use `smtp` below. |
| `zeptomail` | `ZEPTOMAIL_SEND_TOKEN` | Use the [mail agent’s send token](https://www.zoho.com/zeptomail/help/api/email-sending.html). Set `ZEPTOMAIL_REGION=us` or `eu`. The default is `us`. |
| `mandrill` | `MANDRILL_API_KEY` | Use a [Mailchimp Transactional API key](https://mailchimp.com/developer/transactional/docs/fundamentals/). The key is sent in the JSON request body, so exclude outbound bodies from logs. |
| `loops` | `LOOPS_API_KEY` | Set `LOOPS_TRANSACTIONAL_ID` for a [published transactional template](https://loops.so/docs/api-reference/send-transactional-email). See the template requirements below. |
| `gmail-api` | `GMAIL_ACCESS_TOKEN` | Authorize the [Gmail send endpoint](https://developers.google.com/workspace/gmail/api/reference/rest/v1/users.messages/send) for the authenticated user. |
| `microsoft-graph` | `MICROSOFT_GRAPH_ACCESS_TOKEN` | Grant [Microsoft Graph Mail.Send](https://learn.microsoft.com/en-us/graph/api/user-sendmail). By default Forest uses `/me/sendMail`. Set `MICROSOFT_GRAPH_MAILBOX` to a user ID or principal name for `/users/{id}/sendMail`, including application permissions. |

### Use SMTP, Gmail or Microsoft 365

For a standard SMTP relay, supply these settings and inject `SMTP_PASSWORD` or `SMTP_ACCESS_TOKEN` through the secret manager. Leave the username and both secrets unset only for a relay that accepts mail without client authentication.

```bash
export FOREST_MAIL_PROVIDER=smtp
export FOREST_MAIL_FROM="Forest Shop <receipts@shop.example>"
export SMTP_HOST=smtp.shop.example
export SMTP_PORT=587
export SMTP_SECURITY=starttls
export SMTP_USERNAME=receipts@shop.example
```

| Provider setting | Server and port | Authentication |
| --- | --- | --- |
| `smtp` | Set `SMTP_HOST`. Defaults to port 587 with STARTTLS. | Supply `SMTP_USERNAME` and one credential when required by the relay. |
| `gmail` | `smtp.gmail.com` on port 587, or 465 with implicit TLS | Use the mailbox as `SMTP_USERNAME` and an [OAuth access token](https://developers.google.com/workspace/gmail/imap/xoauth2-protocol), or `SMTP_PASSWORD` with an app password if permitted by the organization. |
| `microsoft365` | `smtp.office365.com` on port 587 with STARTTLS | Enable SMTP AUTH for the mailbox. Set `SMTP_USERNAME` and `SMTP_ACCESS_TOKEN` with [the appropriate Exchange SMTP permissions](https://learn.microsoft.com/en-us/exchange/client-developer/legacy-protocols/how-to-authenticate-an-imap-pop-smtp-application-by-using-oauth). |

`SMTP_SECURITY=tls` selects implicit TLS and defaults to port 465. `SMTP_SECURITY=starttls` requires a successful upgrade before delivery. SMTP connections opened by `mail.FromEnv` verify the server certificate and require TLS 1.2 or later. If a relay omits STARTTLS, the driver stops before sending credentials or message data.

### Configure a Loops template

Create a transactional template with string variables named `subject`, `text` and `html`. Insert `subject` as the subject and `text` into the body so the account code appears in the rendered email. The `html` variable is a string. Avoid displaying both representations to the recipient. Match the template’s sender to `FOREST_MAIL_FROM` because Loops owns the sender and subject layout.

The adapter sends to a single mailbox with `addToAudience` set to false. A message with CC, BCC, custom headers, reply-to or attachments returns an error before sending. Choose a different provider for those messages.

## Send an application message from Go

For a receipt, configure the mailer once at startup. The following function accepts an already authorized recipient. Use a trusted server-side order lookup to decide who should receive it.

```go
package example

import (
    "context"
    "fmt"

    "github.com/nuulabhq/goforest/mail"
)

func Receipt(ctx context.Context, sender *mail.Mailer, email string, orderID int64) error {
    return sender.Send(ctx, mail.Message{
        To:      []string{email},
        Subject: "Order received",
        Text:    fmt.Sprintf("We received order %d.", orderID),
    })
}

func ConfigureMailer() (*mail.Mailer, error) {
    return mail.FromEnv()
}
```

`mail.FromEnv()` returns an error for an unknown provider, a missing credential or an unsupported region. The default timeout is 15 seconds. Override it with a positive Go duration in `FOREST_MAIL_TIMEOUT`. A shorter caller deadline takes precedence.

Pass the result to `mail.Module(sender)` for dependency injection. Existing code using `mail.NewResendDriver` or `mail.NewSMTPDriver` continues to work. Use [mail templates and notification channels](/docs/batteries-ecosystem/mail-notifications) for localization and normal background delivery. For credentials and one-use codes, use the [encrypted account mail worker](/docs/sdks/account-mail) so the code stays out of ordinary queue payloads.

### Rotate credentials in a long-running service

The environment factory reads once when you construct the mailer. A static OAuth token expires. For Gmail or Graph, provide `HTTPConfig.AccessToken` to retrieve a current token on each send. Your application manages token renewal and protects refresh credentials. A similar callback works with `mail.NewOAuthSMTPDriver`. For an AWS workload role, provide the AWS SDK’s refreshing credentials provider in `HTTPConfig.Credentials`.

```go
package example

import "github.com/nuulabhq/goforest/mail"

func GraphMailer(from, mailbox string, currentToken mail.AccessToken) (*mail.Mailer, error) {
    driver, err := mail.NewHTTPDriver(mail.HTTPConfig{
        Provider:    "microsoft-graph",
        Mailbox:     mailbox,
        AccessToken: currentToken,
    })
    if err != nil {
        return nil, err
    }
    return mail.New(driver, from), nil
}
```

### Send attachments and private copies

Use one mailbox per `To`, `CC` or `BCC` entry. For example, `"Ada <ada@example.test>"` is one entry. Set `ReplyTo` separately. Pass raw bytes in `mail.Attachment.Data`. Forest constructs the MIME or HTTP representation. The provider can impose message, attachment or recipient limits.

Official API endpoints are selected automatically. A programmatic `HTTPConfig.Endpoint` overrides the full URL for a trusted gateway. Use HTTPS. Loopback HTTP is accepted for local tests. The API drivers refuse redirects. Treat provider keys, message bodies and binary attachments as confidential.

## Check errors without sending mail

From the checkout, run the following tests. They use mock HTTP transports, loopback TLS and disposable messages. No provider account or public delivery is required.

```bash
go test -race -count=1 ./mail
```

To test your own code, pass `mail.New(mail.NewFakeDriver(), "sender@example.test")` to the service. Inspect the captured message using [the notification test pattern](/docs/batteries-ecosystem/mail-notifications).

| Symptom | What to check |
| --- | --- |
| Startup rejects configuration | Check the provider spelling, sender address, region, timeout and required settings for the selected provider. |
| HTTP 401 or 403 | Check credential expiry, sending scope, verified sender and regional endpoint. |
| TLS or SMTP authentication fails | Check port, encryption mode, certificate hostname, mailbox policy and OAuth scope. |
| A provider returns HTTP 200 or 202 but Forest reports an acceptance error | Check for rejected or suppressed recipients in the provider console before retrying. Some APIs report individual failures in a successful HTTP response. |
| Delivery timed out | A provider might already have accepted the message. Reconcile delivery state before retrying ordinary mail, and expect possible duplicate attempts from a retrying worker. |
| The request succeeded but no email arrived | Check the worker, sender verification, regional or sandbox restrictions, suppression list, bounce events and spam filtering. Provider acceptance does not establish delivery. |

For driver failures, inspect `*mail.DeliveryError` with `errors.As`. Its `Provider`, `StatusCode` and `Stage` fields provide diagnostics without logging the provider response body. Application-level errors can be further generalized by the account worker to preserve privacy. Return to [sign-in and password recovery](/docs/sdks/identity-providers) to check the entire flow.
