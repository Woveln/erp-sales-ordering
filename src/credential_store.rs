use crate::{Error, Result};
use axum::http::StatusCode;
use base64::{Engine, engine::general_purpose::STANDARD};
use ring::{
    aead,
    rand::{SecureRandom, SystemRandom},
};
use sqlx::SqlitePool;
use std::{
    fs::{self, OpenOptions},
    io::{ErrorKind, Write},
};

const AAD: &[u8] = b"sales-ordering/zhibang-directory-account/v1";

fn unavailable() -> Error {
    Error(
        StatusCode::INTERNAL_SERVER_ERROR,
        "无法读取或保护智邦同步凭据".into(),
    )
}

fn key(db: &SqlitePool, create: bool) -> Result<aead::LessSafeKey> {
    let filename = db
        .connect_options()
        .get_filename()
        .with_extension("credentials.key");
    let bytes = match fs::read(&filename) {
        Ok(bytes) => bytes,
        Err(error) if create && error.kind() == ErrorKind::NotFound => {
            let mut bytes = vec![0; 32];
            SystemRandom::new()
                .fill(&mut bytes)
                .map_err(|_| unavailable())?;
            let mut options = OpenOptions::new();
            options.write(true).create_new(true);
            #[cfg(unix)]
            {
                use std::os::unix::fs::OpenOptionsExt;
                options.mode(0o600);
            }
            options
                .open(filename)
                .and_then(|mut file| {
                    file.write_all(&bytes)?;
                    file.sync_all()
                })
                .map_err(|_| unavailable())?;
            bytes
        }
        Err(_) => return Err(unavailable()),
    };
    aead::UnboundKey::new(&aead::AES_256_GCM, &bytes)
        .map(aead::LessSafeKey::new)
        .map_err(|_| unavailable())
}

pub(super) fn seal(db: &SqlitePool, mut plaintext: Vec<u8>) -> Result<String> {
    let mut nonce = [0; aead::NONCE_LEN];
    SystemRandom::new()
        .fill(&mut nonce)
        .map_err(|_| unavailable())?;
    key(db, true)?
        .seal_in_place_append_tag(
            aead::Nonce::assume_unique_for_key(nonce),
            aead::Aad::from(AAD),
            &mut plaintext,
        )
        .map_err(|_| unavailable())?;
    Ok(STANDARD.encode([nonce.as_slice(), &plaintext].concat()))
}

pub(super) fn open(db: &SqlitePool, encoded: &str) -> Result<Vec<u8>> {
    let mut value = STANDARD.decode(encoded).map_err(|_| unavailable())?;
    let (nonce, ciphertext) = value
        .split_at_mut_checked(aead::NONCE_LEN)
        .ok_or_else(unavailable)?;
    let nonce = aead::Nonce::try_assume_unique_for_key(nonce).map_err(|_| unavailable())?;
    Ok(key(db, false)?
        .open_in_place(nonce, aead::Aad::from(AAD), ciphertext)
        .map_err(|_| unavailable())?
        .to_vec())
}
