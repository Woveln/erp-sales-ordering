use crate::Result;
use std::{
    collections::HashMap,
    future::Future,
    hash::Hash,
    sync::{Arc, Mutex},
    time::Duration,
};
use tokio::{sync::Mutex as AsyncMutex, time::Instant};

const MAX_ENTRIES: usize = 256;

type Entry<V> = Arc<AsyncMutex<Option<(Instant, V)>>>;

pub(super) struct QueryCache<K, V>(Mutex<HashMap<K, Entry<V>>>);

impl<K, V> Default for QueryCache<K, V> {
    fn default() -> Self {
        Self(Mutex::default())
    }
}

impl<K: Eq + Hash + Clone, V: Clone> QueryCache<K, V> {
    pub(super) async fn get(
        &self,
        key: K,
        ttl: Duration,
        fresh: bool,
        fetch: impl Future<Output = Result<V>>,
    ) -> Result<V> {
        let Some(entry) = self.entry(key, ttl) else {
            return fetch.await;
        };
        let mut cached = entry.lock().await;
        if !fresh
            && let Some((fetched_at, value)) = cached.as_ref()
            && fetched_at.elapsed() < ttl
        {
            return Ok(value.clone());
        }
        *cached = None;
        let value = fetch.await?;
        *cached = Some((Instant::now(), value.clone()));
        Ok(value)
    }

    fn entry(&self, key: K, ttl: Duration) -> Option<Entry<V>> {
        let mut entries = self.0.lock().expect("catalog query cache lock");
        if let Some(entry) = entries.get(&key) {
            return Some(entry.clone());
        }
        if entries.len() >= MAX_ENTRIES {
            entries.retain(|_, entry| {
                Arc::strong_count(entry) > 1
                    || entry
                        .try_lock()
                        .ok()
                        .and_then(|value| value.as_ref().map(|(at, _)| at.elapsed() < ttl))
                        .unwrap_or(false)
            });
            if entries.len() >= MAX_ENTRIES {
                let oldest = entries
                    .iter()
                    .filter(|(_, entry)| Arc::strong_count(entry) == 1)
                    .filter_map(|(key, entry)| {
                        let value = entry.try_lock().ok()?;
                        Some((key.clone(), value.as_ref()?.0))
                    })
                    .min_by_key(|(_, time)| *time)?
                    .0;
                entries.remove(&oldest);
            }
        }
        Some(entries.entry(key).or_default().clone())
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::future::ready;

    #[tokio::test]
    async fn queries_share_inflight_reads_and_refresh_after_expiry_or_final_check() {
        let cache = QueryCache::default();
        let ttl = Duration::from_secs(300);
        let key = ("session-a", 42);
        let (first, second) = tokio::join!(
            cache.get(key, ttl, false, async {
                tokio::task::yield_now().await;
                Ok(100)
            }),
            cache.get(key, ttl, false, async {
                panic!("duplicate upstream query")
            }),
        );
        assert_eq!((first.unwrap(), second.unwrap()), (100, 100));
        assert_eq!(
            cache
                .get(("session-a", 43), ttl, false, ready(Ok(200)))
                .await
                .unwrap(),
            200
        );
        assert_eq!(
            cache
                .get(("session-b", 42), ttl, false, ready(Ok(300)))
                .await
                .unwrap(),
            300
        );
        assert_eq!(
            cache
                .get(key, Duration::ZERO, false, ready(Ok(110)))
                .await
                .unwrap(),
            110
        );
        assert_eq!(
            cache.get(key, ttl, true, ready(Ok(120))).await.unwrap(),
            120
        );
        assert_eq!(cache.get(key, ttl, false, ready(Ok(0))).await.unwrap(), 120);
        assert!(
            cache
                .get(
                    key,
                    ttl,
                    true,
                    ready(Err(crate::Error::bad("upstream unavailable")))
                )
                .await
                .is_err()
        );
        assert_eq!(
            cache.get(key, ttl, false, ready(Ok(130))).await.unwrap(),
            130
        );
    }
}
