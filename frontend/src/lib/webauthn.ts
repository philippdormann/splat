// Browser side of the WebAuthn ceremony. The Go library sends the standard
// JSON option shapes (base64url strings); navigator.credentials expects
// binary fields. Keeping this conversion here avoids a client dependency and
// lets both the explicit "Sign in with a passkey" button and native
// autofill share one code path.

import type {
  WebAuthnCreationOptionsJSON,
  WebAuthnDescriptorJSON,
  WebAuthnRequestOptionsJSON,
} from "$lib/api";

function decode(value: string): Uint8Array<ArrayBuffer> {
  const base64 = value.replace(/-/g, "+").replace(/_/g, "/");
  const padded = base64 + "=".repeat((4 - (base64.length % 4)) % 4);
  const binary = atob(padded);
  const bytes = new Uint8Array(new ArrayBuffer(binary.length));
  for (let i = 0; i < binary.length; i++) bytes[i] = binary.charCodeAt(i);
  return bytes;
}

function descriptor(value: WebAuthnDescriptorJSON): PublicKeyCredentialDescriptor {
  return {
    type: value.type,
    id: decode(value.id),
    transports: value.transports,
  };
}

export function creationOptions(json: WebAuthnCreationOptionsJSON): PublicKeyCredentialCreationOptions {
  return {
    rp: json.rp,
    user: {
      id: decode(json.user.id),
      name: json.user.name,
      displayName: json.user.displayName,
    },
    challenge: decode(json.challenge),
    pubKeyCredParams: json.pubKeyCredParams,
    timeout: json.timeout,
    excludeCredentials: json.excludeCredentials?.map(descriptor),
    authenticatorSelection: json.authenticatorSelection,
    attestation: json.attestation,
  };
}

export function requestOptions(json: WebAuthnRequestOptionsJSON): PublicKeyCredentialRequestOptions {
  return {
    challenge: decode(json.challenge),
    rpId: json.rpId,
    timeout: json.timeout,
    userVerification: json.userVerification,
    allowCredentials: json.allowCredentials?.map(descriptor),
  };
}

// toJSON() is the standardized way to send a credential back to the RP.
// Older Safari versions expose raw ArrayBuffers instead, hence the fallback.
function encode(value: ArrayBuffer | ArrayBufferView): string {
  const bytes = value instanceof ArrayBuffer ? new Uint8Array(value) : new Uint8Array(value.buffer, value.byteOffset, value.byteLength);
  let binary = "";
  for (const b of bytes) binary += String.fromCharCode(b);
  return btoa(binary).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
}

function credentialJSON(credential: PublicKeyCredential): unknown {
  const withJSON = credential as PublicKeyCredential & { toJSON?: () => unknown };
  if (typeof withJSON.toJSON === "function") return withJSON.toJSON();
  const response = credential.response as AuthenticatorAttestationResponse | AuthenticatorAssertionResponse;
  const raw: Record<string, unknown> = {
    id: credential.id,
    rawId: encode(credential.rawId),
    type: credential.type,
    clientDataJSON: encode(response.clientDataJSON),
  };
  if ("attestationObject" in response) {
    raw.attestationObject = encode(response.attestationObject);
  } else {
    raw.authenticatorData = encode(response.authenticatorData);
    raw.signature = encode(response.signature);
    raw.userHandle = response.userHandle ? encode(response.userHandle) : null;
  }
  return { id: credential.id, rawId: raw.rawId, type: credential.type, response: raw };
}

export async function createPasskey(json: WebAuthnCreationOptionsJSON): Promise<unknown> {
  const credential = await navigator.credentials.create({ publicKey: creationOptions(json) });
  if (!(credential instanceof PublicKeyCredential)) {
    throw new Error("This browser did not create a passkey.");
  }
  return credentialJSON(credential);
}

export async function getPasskey(json: WebAuthnRequestOptionsJSON, mediation?: string): Promise<unknown> {
  const options: CredentialRequestOptions = { publicKey: requestOptions(json) };
  if (mediation) options.mediation = mediation as CredentialMediationRequirement;
  const credential = await navigator.credentials.get(options);
  if (!(credential instanceof PublicKeyCredential)) {
    throw new Error("This browser did not return a passkey.");
  }
  return credentialJSON(credential);
}

// Conditional mediation shows available passkeys in the username field's
// autofill; unsupported browsers simply get the explicit button instead.
export async function conditionalMediationAvailable(): Promise<boolean> {
  const pkc = PublicKeyCredential as typeof PublicKeyCredential & {
    isConditionalMediationAvailable?: () => Promise<boolean>;
  };
  if (typeof pkc.isConditionalMediationAvailable !== "function") return false;
  try {
    return await pkc.isConditionalMediationAvailable();
  } catch {
    return false;
  }
}
