import type { AuthClient } from "@forest/auth";

type Challenge = { publicKey: PublicKeyCredentialRequestOptionsJSON };

// The browser handles the authenticator and user verification. The API only
// receives a public credential response. Never serialize a private key.
export async function signInWithPasskey(
  auth: AuthClient,
  opts: { provider?: string; factor?: string; signal?: AbortSignal } = {},
) {
  return auth.signInWithPasskey<Challenge>({
    provider: opts.provider ?? "passkey",
    factor: opts.factor,
    authorize: async (challenge) => {
      const publicKey = PublicKeyCredential.parseRequestOptionsFromJSON(
        challenge.publicKey,
      );
      const credential = await navigator.credentials.get({
        publicKey,
        signal: opts.signal,
      });
      if (!(credential instanceof PublicKeyCredential))
        throw new Error("No passkey selected");
      return credential.toJSON();
    },
  });
}

export async function enrollPasskey(
  auth: AuthClient,
  options: { signal?: AbortSignal } = {},
) {
  const { id, challenge } = await auth.beginPasskeyEnrollment<{
    publicKey: PublicKeyCredentialCreationOptionsJSON;
  }>();
  const publicKey = PublicKeyCredential.parseCreationOptionsFromJSON(
    challenge.publicKey,
  );
  const credential = await navigator.credentials.create({
    publicKey,
    signal: options.signal,
  });
  if (!(credential instanceof PublicKeyCredential))
    throw new Error("No credential created");
  await auth.completePasskeyEnrollment(id, credential.toJSON());
}
