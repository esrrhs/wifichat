package com.wirelessdebug.service;

import java.io.ByteArrayOutputStream;
import java.io.File;
import java.io.FileInputStream;
import java.io.FileOutputStream;
import java.io.IOException;
import java.math.BigInteger;
import java.nio.charset.StandardCharsets;
import java.security.KeyFactory;
import java.security.KeyPair;
import java.security.KeyPairGenerator;
import java.security.PrivateKey;
import java.security.SecureRandom;
import java.security.Signature;
import java.security.cert.CertificateFactory;
import java.security.cert.X509Certificate;
import java.security.interfaces.RSAPrivateCrtKey;
import java.security.interfaces.RSAPublicKey;
import java.security.spec.PKCS8EncodedKeySpec;
import java.text.SimpleDateFormat;
import java.util.Date;
import java.util.Locale;
import java.util.TimeZone;
import java.util.Base64;

/**
 * Generates the RSA key and matching self-signed X.509 certificate required by
 * Android's wireless-debugging ADB pairing protocol.
 */
final class AdbIdentityGenerator {
    private AdbIdentityGenerator() {}

    static void ensure(File keyFile, File certFile) throws Exception {
        if (isUsable(keyFile, certFile)) return;

        KeyPairGenerator generator = KeyPairGenerator.getInstance("RSA");
        generator.initialize(2048, new SecureRandom());
        KeyPair pair = generator.generateKeyPair();

        writeAtomic(keyFile, pem("PRIVATE KEY", pair.getPrivate().getEncoded()));
        writeAtomic(certFile, pem("CERTIFICATE", selfSignedCertificate(pair)));
    }

    private static boolean isUsable(File keyFile, File certFile) {
        if (!keyFile.isFile() || !certFile.isFile()) return false;
        try {
            PrivateKey key = loadPrivateKey(keyFile);
            X509Certificate cert = loadCertificate(certFile);
            if (!(key instanceof RSAPrivateCrtKey)
                    || !(cert.getPublicKey() instanceof RSAPublicKey)) return false;
            return ((RSAPrivateCrtKey) key).getModulus()
                    .equals(((RSAPublicKey) cert.getPublicKey()).getModulus());
        } catch (Throwable t) {
            return false;
        }
    }

    private static PrivateKey loadPrivateKey(File file) throws Exception {
        byte[] encoded;
        try (FileInputStream in = new FileInputStream(file)) {
            encoded = readAll(in);
        }
        String body = new String(encoded, StandardCharsets.US_ASCII)
                .replace("-----BEGIN PRIVATE KEY-----", "")
                .replace("-----END PRIVATE KEY-----", "")
                .replaceAll("\\s", "");
        return KeyFactory.getInstance("RSA").generatePrivate(
                new PKCS8EncodedKeySpec(Base64.getDecoder().decode(body)));
    }

    private static X509Certificate loadCertificate(File file) throws Exception {
        try (FileInputStream in = new FileInputStream(file)) {
            return (X509Certificate) CertificateFactory.getInstance("X.509")
                    .generateCertificate(in);
        }
    }

    private static byte[] readAll(FileInputStream in) throws IOException {
        ByteArrayOutputStream out = new ByteArrayOutputStream();
        byte[] buffer = new byte[8192];
        int n;
        while ((n = in.read(buffer)) >= 0) out.write(buffer, 0, n);
        return out.toByteArray();
    }

    private static void writeAtomic(File target, byte[] contents) throws IOException {
        File temp = new File(target.getParentFile(), target.getName() + ".tmp");
        try (FileOutputStream out = new FileOutputStream(temp)) {
            out.write(contents);
            out.flush();
            out.getFD().sync();
        }
        if (target.exists() && !target.delete()) {
            throw new IOException("cannot replace " + target);
        }
        if (!temp.renameTo(target)) {
            temp.delete();
            throw new IOException("cannot install " + target);
        }
    }

    private static byte[] pem(String label, byte[] der) {
        String text = "-----BEGIN " + label + "-----\n"
                + Base64.getEncoder().encodeToString(der)
                + "\n-----END " + label + "-----\n";
        return text.getBytes(StandardCharsets.US_ASCII);
    }

    private static byte[] selfSignedCertificate(KeyPair pair) throws Exception {
        long now = System.currentTimeMillis();
        Date notBefore = new Date(now - 60_000L);
        Date notAfter = new Date(now + 10L * 365 * 24 * 60 * 60 * 1000);
        byte[] algorithm = sequence(oid("1.2.840.113549.1.1.11"), nullValue());
        byte[] name = name();
        byte[] tbs = sequence(
                explicit(0, integer(BigInteger.valueOf(2))),
                integer(randomSerial()),
                algorithm,
                name,
                sequence(utcTime(notBefore), utcTime(notAfter)),
                name,
                pair.getPublic().getEncoded());

        Signature signature = Signature.getInstance("SHA256withRSA");
        signature.initSign(pair.getPrivate());
        signature.update(tbs);
        return sequence(tbs, algorithm, bitString(signature.sign()));
    }

    private static BigInteger randomSerial() {
        byte[] serial = new byte[16];
        new SecureRandom().nextBytes(serial);
        serial[0] &= 0x7f;
        if (serial[0] == 0) serial[0] = 1;
        return new BigInteger(serial);
    }

    private static byte[] name() {
        return sequence(
                set(sequence(oid("2.5.4.6"), printable("US"))),
                set(sequence(oid("2.5.4.10"), utf8("WiFiChat"))),
                set(sequence(oid("2.5.4.11"), utf8("ADB"))),
                set(sequence(oid("2.5.4.3"), utf8("wifichat@android"))));
    }

    private static byte[] utcTime(Date date) {
        SimpleDateFormat format = new SimpleDateFormat("yyMMddHHmmss'Z'", Locale.US);
        format.setTimeZone(TimeZone.getTimeZone("UTC"));
        String value = format.format(date);
        return tagged(0x17, value.getBytes(StandardCharsets.US_ASCII));
    }

    private static byte[] oid(String dotted) {
        String[] parts = dotted.split("\\.");
        ByteArrayOutputStream out = new ByteArrayOutputStream();
        out.write(Integer.parseInt(parts[0]) * 40 + Integer.parseInt(parts[1]));
        for (int i = 2; i < parts.length; i++) {
            int value = Integer.parseInt(parts[i]);
            byte[] stack = new byte[5];
            int index = stack.length - 1;
            stack[index] = (byte) (value & 0x7f);
            while ((value >>= 7) != 0) {
                stack[--index] = (byte) ((value & 0x7f) | 0x80);
            }
            while (index < stack.length) out.write(stack[index++]);
        }
        return tagged(0x06, out.toByteArray());
    }

    private static byte[] integer(BigInteger value) {
        return tagged(0x02, value.toByteArray());
    }

    private static byte[] printable(String value) {
        return tagged(0x13, value.getBytes(StandardCharsets.US_ASCII));
    }

    private static byte[] utf8(String value) {
        return tagged(0x0c, value.getBytes(StandardCharsets.UTF_8));
    }

    private static byte[] nullValue() {
        return new byte[]{0x05, 0x00};
    }

    private static byte[] bitString(byte[] value) {
        byte[] content = new byte[value.length + 1];
        System.arraycopy(value, 0, content, 1, value.length);
        return tagged(0x03, content);
    }

    private static byte[] explicit(int tag, byte[] value) {
        return tagged(0xa0 | tag, value);
    }

    private static byte[] sequence(byte[]... values) {
        return tagged(0x30, concat(values));
    }

    private static byte[] set(byte[] value) {
        return tagged(0x31, value);
    }

    private static byte[] tagged(int tag, byte[] value) {
        ByteArrayOutputStream out = new ByteArrayOutputStream();
        out.write(tag);
        byte[] length = length(value.length);
        out.write(length, 0, length.length);
        out.write(value, 0, value.length);
        return out.toByteArray();
    }

    private static byte[] length(int value) {
        if (value < 128) return new byte[]{(byte) value};
        int bytes = 0;
        int n = value;
        while (n != 0) {
            bytes++;
            n >>>= 8;
        }
        byte[] out = new byte[bytes + 1];
        out[0] = (byte) (0x80 | bytes);
        for (int i = bytes; i > 0; i--) {
            out[i] = (byte) (value & 0xff);
            value >>>= 8;
        }
        return out;
    }

    private static byte[] concat(byte[]... values) {
        ByteArrayOutputStream out = new ByteArrayOutputStream();
        for (byte[] value : values) out.write(value, 0, value.length);
        return out.toByteArray();
    }
}
