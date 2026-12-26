package identity

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"time"

	"github.com/nuulabhq/goforest/blueprint/services"
	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
)

// Factors is a mandatory second factor when its Check method is installed
// as services.Options.CheckFactor. Store each user's seed encrypted. The two
// consume functions must atomically claim a time step or delete a matching
// recovery digest in the same account. Return false on any storage failure.
type Factors struct {
	Secret          func(context.Context, services.User) (string, error)
	ConsumeStep     func(context.Context, services.User, int64) bool
	ConsumeRecovery func(context.Context, services.User, string) bool
}

func (f Factors) Check(ctx context.Context, user services.User, code string) error {
	return f.checkAt(ctx, user, code, time.Now().UTC())
}
func (f Factors) checkAt(ctx context.Context, user services.User, code string, now time.Time) error {
	if ctx.Err() != nil || user.ID == "" || len(code) == 0 {
		return errLogin
	}
	if len(code) == 6 && f.Secret != nil && f.ConsumeStep != nil {
		secret, err := f.Secret(ctx, user)
		if err != nil || secret == "" {
			return errLogin
		}
		for _, shift := range []time.Duration{0, -30 * time.Second, 30 * time.Second} {
			instant := now.Add(shift)
			want, err := totp.ValidateCustom(code, secret, instant, totp.ValidateOpts{Period: 30, Skew: 0, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1})
			if err == nil && want && f.ConsumeStep(ctx, user, instant.Unix()/30) {
				return nil
			}
		}
	} else if len(code) >= 24 && f.ConsumeRecovery != nil && f.ConsumeRecovery(ctx, user, recoveryDigest(code)) {
		return nil
	}
	return errLogin
}
func recoveryDigest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// NewRecoveryCode returns a printable one-use code and the digest to store.
func NewRecoveryCode() (code, digest string) { code = rand.Text(); return code, recoveryDigest(code) }
