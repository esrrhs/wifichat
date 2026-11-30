package com.wirelessdebug.service;

import org.junit.Test;

import java.io.File;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.security.KeyFactory;
import java.security.PrivateKey;
import java.security.cert.CertificateFactory;
import java.security.cert.X509Certificate;
import java.security.interfaces.RSAPrivateCrtKey;
import java.security.interfaces.RSAPublicKey;
import java.security.spec.PKCS8EncodedKeySpec;
import java.util.Base64;

import static org.junit.Assert.assertArrayEquals;
import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertTrue;

public class AdbIdentityGeneratorTest {
    @Test
    public void generatesMatchingCertificateAndReusesIt() throws Exception {
        File dir = Files.createTempDirectory("wifichat-adb-identity").toFile();
        File key = new File(dir, "adbkey");
        File cert = new File(dir, "adbcert.pem");

        AdbIdentityGenerator.ensure(key, cert);
        assertTrue(key.isFile());
        assertTrue(cert.isFile());
        assertMatchingIdentity(key, cert);

        byte[] originalKey = Files.readAllBytes(key.toPath());
        byte[] originalCert = Files.readAllBytes(cert.toPath());
        AdbIdentityGenerator.ensure(key, cert);
        assertArrayEquals(originalKey, Files.readAllBytes(key.toPath()));
        assertArrayEquals(originalCert, Files.readAllBytes(cert.toPath()));
    }

    @Test
    public void regeneratesWhenStoredIdentityIsCorrupt() throws Exception {
        File dir = Files.createTempDirectory("wifichat-adb-identity").toFile();
        File key = new File(dir, "adbkey");
        File cert = new File(dir, "adbcert.pem");
        Files.write(key.toPath(), "corrupt".getBytes(StandardCharsets.US_ASCII));
        Files.write(cert.toPath(), "corrupt".getBytes(StandardCharsets.US_ASCII));

        AdbIdentityGenerator.ensure(key, cert);

        assertMatchingIdentity(key, cert);
    }

    private static void assertMatchingIdentity(File keyFile, File certFile) throws Exception {
        String pem = new String(Files.readAllBytes(keyFile.toPath()), StandardCharsets.US_ASCII)
                .replace("-----BEGIN PRIVATE KEY-----", "")
                .replace("-----END PRIVATE KEY-----", "")
                .replaceAll("\\s", "");
        PrivateKey key = KeyFactory.getInstance("RSA").generatePrivate(
                new PKCS8EncodedKeySpec(Base64.getDecoder().decode(pem)));
        X509Certificate cert = (X509Certificate) CertificateFactory.getInstance("X.509")
                .generateCertificate(Files.newInputStream(certFile.toPath()));

        assertEquals(
                ((RSAPrivateCrtKey) key).getModulus(),
                ((RSAPublicKey) cert.getPublicKey()).getModulus());
        cert.verify(cert.getPublicKey());
    }
}
