package cmp

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"fmt"
)

func encryptLegacyChallenge(public crypto.PublicKey, der []byte) ([]byte, error) {
	key, ok := public.(*rsa.PublicKey)
	if !ok {
		return nil, fmt.Errorf("CMP v2 challenge requires RSA")
	}
	return rsa.EncryptPKCS1v15(rand.Reader, key, der) //nolint:staticcheck // Required by legacy CMP v2 challenge transport.
}

func decryptLegacyChallenge(key crypto.PrivateKey, der []byte) ([]byte, error) {
	decrypter, ok := key.(crypto.Decrypter)
	if !ok {
		return nil, fmt.Errorf("CMP v2 POP key cannot decrypt")
	}
	return decrypter.Decrypt(rand.Reader, der, &rsa.PKCS1v15DecryptOptions{}) //nolint:staticcheck // Required by legacy CMP v2 challenge transport.
}
