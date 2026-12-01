// Look-alike characters (0/O, 1/l/I) are left out so a password read off
// the screen can be typed into a mail client without guessing.
export const PASSWORD_ALPHABET = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789!@#$%^&*-_=+";

// generatePassword draws from the platform CSPRNG. Bytes at or above the
// largest multiple of the alphabet size are discarded so every character
// is equally likely.
export function generatePassword(length = 20): string {
  const limit = 256 - (256 % PASSWORD_ALPHABET.length);
  let out = "";
  while (out.length < length) {
    const bytes = globalThis.crypto.getRandomValues(new Uint8Array(length - out.length));
    for (const byte of bytes) {
      if (byte < limit) out += PASSWORD_ALPHABET[byte % PASSWORD_ALPHABET.length];
    }
  }
  return out;
}
