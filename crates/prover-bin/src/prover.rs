use crate::zk_circuits_handler::universal::UniversalHandler;
use async_trait::async_trait;
use eyre::Result;
use scroll_proving_sdk::{
    config::Config as SdkConfig,
    prover::{
        proving_service::{
            GetVkRequest, GetVkResponse, ProveRequest, ProveResponse, QueryTaskRequest,
            QueryTaskResponse, TaskStatus,
        },
        types::ProofType,
        ProvingService,
    },
};
use scroll_zkvm_types::{proof::StarkProof, ProvingTask};
use serde::{Deserialize, Serialize};
use std::{
    collections::HashMap,
    fs::File,
    path::{Path, PathBuf},
    sync::{Arc, LazyLock},
    time::{SystemTime, UNIX_EPOCH},
};
use tokio::{runtime::Handle, sync::Mutex, task::JoinHandle};

#[derive(Clone, Serialize, Deserialize)]
pub struct AssetsLocationData {
    /// the base url to form a general downloading url for an asset, MUST HAVE A TRAILING SLASH
    pub base_url: url::Url,
    #[serde(default)]
    /// a altered url for specififed vk
    pub asset_detours: HashMap<String, url::Url>,
    /// when asset file existed, do not verify from network, help for debugging stuffs
    #[serde(default)]
    pub debug_mode: bool,
}

impl AssetsLocationData {
    pub fn gen_asset_url(&self, vk_as_path: &str, proof_type: ProofType) -> Result<url::Url> {
        Ok(self.base_url.join(
            match proof_type {
                ProofType::Chunk => format!("chunk/{vk_as_path}/"),
                ProofType::Batch => format!("batch/{vk_as_path}/"),
                ProofType::Bundle => format!("bundle/{vk_as_path}/"),
                t => eyre::bail!("unrecognized proof type: {}", t as u8),
            }
            .as_str(),
        )?)
    }

    pub fn validate(&self) -> Result<()> {
        if !self.base_url.path().ends_with('/') {
            eyre::bail!(
                "base_url must have a trailing slash, got: {}",
                self.base_url
            );
        }
        Ok(())
    }

    /// Pre-flight check: verify the asset base URL is reachable before any proving.
    /// S3 buckets typically return 403 for directory listings, which is expected and OK.
    /// A connection error (DNS failure, timeout) indicates a bad URL.
    pub async fn preflight_check(&self) -> Result<()> {
        let client = reqwest::Client::new();
        match client.head(self.base_url.clone()).send().await {
            Ok(resp) => {
                let status = resp.status();
                if status.is_success() || status.as_u16() == 403 {
                    // 403 on S3 directory listing is normal — bucket listing is disabled
                    Ok(())
                } else {
                    eyre::bail!(
                        "Asset URL returned unexpected status {}: {}",
                        status,
                        self.base_url
                    )
                }
            }
            Err(e) => {
                eyre::bail!(
                    "Asset URL unreachable: {}\n  Caused by: {}\n  Check the base_url in your prover config (common issue: extra 'releases/' path segment).",
                    self.base_url,
                    e
                )
            }
        }
    }

    pub async fn get_asset(
        &self,
        vk: &str,
        url_base: &url::Url,
        base_path: impl AsRef<Path>,
    ) -> Result<PathBuf> {
        // agg_vk.bin is the pre-built aggregation verifying key (zkvm-prover
        // v0.9.0+); without it the prover derives the VK from the SDK, which is
        // slow and allocates GPU memory that is never reclaimed.
        let download_files = ["app.vmexe", "openvm.toml", "agg_vk.bin"];

        // Step 1: Create a local path for storage
        let storage_path = base_path.as_ref().join(vk);
        std::fs::create_dir_all(&storage_path)?;

        // Step 2 & 3: Download each file if needed
        let client = reqwest::Client::new();

        for filename in download_files.iter() {
            let local_file_path = storage_path.join(filename);
            let download_url = url_base.join(filename)?;

            // Check if file already exists
            if local_file_path.exists() {
                // Get file metadata to check size
                if let Ok(metadata) = std::fs::metadata(&local_file_path) {
                    // Make a HEAD request to get remote file size
                    if self.debug_mode {
                        println!(
                            "File {} already exists, skipping download under debugmode",
                            filename
                        );
                        continue;
                    }

                    if let Ok(head_resp) = client.head(download_url.clone()).send().await {
                        if let Some(content_length) = head_resp.headers().get("content-length") {
                            if let Ok(remote_size) =
                                content_length.to_str().unwrap_or("0").parse::<u64>()
                            {
                                // If sizes match, skip download
                                if metadata.len() == remote_size {
                                    println!("File {} already exists with matching size, skipping download", filename);
                                    continue;
                                }
                            }
                        }
                    }
                }
            }

            println!("Downloading {} from {}", filename, download_url);

            let response = client.get(download_url).send().await?;
            if !response.status().is_success() {
                eyre::bail!(
                    "Failed to download {}: HTTP status {}",
                    filename,
                    response.status()
                );
            }

            // Stream the content directly to file instead of loading into memory
            let mut file = std::fs::File::create(&local_file_path)?;
            let mut stream = response.bytes_stream();

            use futures_util::StreamExt;
            while let Some(chunk) = stream.next().await {
                std::io::Write::write_all(&mut file, &chunk?)?;
            }
        }

        // Step 4: Return the storage path
        Ok(storage_path)
    }
}

#[derive(Clone, Serialize, Deserialize)]
pub struct LocalProverConfig {
    pub sdk_config: SdkConfig,
    pub circuits: HashMap<String, CircuitConfig>,
}

impl LocalProverConfig {
    pub fn from_reader<R>(reader: R) -> Result<Self>
    where
        R: std::io::Read,
    {
        serde_json::from_reader(reader).map_err(|e| eyre::eyre!(e))
    }

    pub fn from_file(file_name: String) -> Result<Self> {
        let file = File::open(file_name)?;
        Self::from_reader(&file)
    }
}

#[derive(Clone, Serialize, Deserialize)]
pub struct CircuitConfig {
    /// The path to save assets for a specified hard fork phase
    pub workspace_path: String,
    #[serde(flatten)]
    /// The location data for dynamic loading
    pub location_data: AssetsLocationData,
    /// cached vk value to save some initial cost, for debugging only
    #[serde(default)]
    pub vks: HashMap<ProofType, String>,
    /// Child circuit VKs used to enable OpenVM deferral for aggregation tasks.
    /// Required for batch (child=chunk) and bundle (child=batch) proving in v0.9.0+.
    #[serde(default)]
    pub child_circuit_vks: HashMap<ProofType, String>,
    /// Guest releases this prover serves for the fork, each as its chunk, batch and bundle VKs
    /// (keys 1, 2, 3). A batch or bundle task takes its child VKs from the release that holds the
    /// task's own VK, so one config serves the tasks of several releases (for example across the
    /// switch to validium). Without a match, the child VKs come from `child_circuit_vks`.
    #[serde(default)]
    pub releases: Vec<HashMap<ProofType, String>>,
}

impl CircuitConfig {
    /// The VK of `child` for an aggregation task of type `parent` whose own VK is `parent_vk`.
    fn child_vk(&self, parent: ProofType, parent_vk: &str, child: ProofType) -> Option<&String> {
        self.releases
            .iter()
            .find(|release| release.get(&parent).is_some_and(|vk| vk == parent_vk))
            .and_then(|release| release.get(&child))
            .or_else(|| self.child_circuit_vks.get(&child))
    }

    /// The VKs that only releases without `vk` hold. Empty if no release holds `vk`.
    fn other_release_vks(&self, vk: &str) -> Vec<&String> {
        let holds =
            |release: &HashMap<ProofType, String>, vk: &str| release.values().any(|v| v == vk);
        let own: Vec<_> = self.releases.iter().filter(|r| holds(r, vk)).collect();
        let mut others = Vec::new();
        if own.is_empty() {
            return others;
        }
        for release in self.releases.iter().filter(|r| !holds(r, vk)) {
            for other in release.values() {
                if !own.iter().any(|r| holds(r, other)) && !others.contains(&other) {
                    others.push(other);
                }
            }
        }
        others
    }
}

pub struct LocalProver {
    config: LocalProverConfig,
    next_task_id: u64,
    current_task: Option<JoinHandle<Result<String>>>,

    handlers: HashMap<String, Arc<Mutex<UniversalHandler>>>,
}

#[async_trait]
impl ProvingService for LocalProver {
    fn is_local(&self) -> bool {
        true
    }
    async fn get_vks(&self, _: GetVkRequest) -> GetVkResponse {
        // get vk has been deprecated in new prover with dynamic asset loading scheme
        GetVkResponse {
            vks: vec![],
            error: None,
        }
    }
    async fn prove(&mut self, req: ProveRequest) -> ProveResponse {
        match self.do_prove(req).await {
            Ok(resp) => resp,
            Err(e) => ProveResponse {
                status: TaskStatus::Failed,
                error: Some(format!("failed to request proof: {}", e)),
                ..Default::default()
            },
        }
    }

    async fn query_task(&mut self, req: QueryTaskRequest) -> QueryTaskResponse {
        if let Some(handle) = &mut self.current_task {
            if handle.is_finished() {
                return match handle.await {
                    Ok(Ok(proof)) => QueryTaskResponse {
                        task_id: req.task_id,
                        status: TaskStatus::Success,
                        proof: Some(proof),
                        ..Default::default()
                    },
                    Ok(Err(e)) => QueryTaskResponse {
                        task_id: req.task_id,
                        status: TaskStatus::Failed,
                        error: Some(format!("proving task failed: {}", e)),
                        ..Default::default()
                    },
                    Err(e) => {
                        if e.is_panic() {
                            // simply re-throw panic for any panicking in proving process,
                            // cause worker loop and the whole prover exit
                            std::panic::resume_unwind(e.into_panic());
                        }

                        QueryTaskResponse {
                            task_id: req.task_id,
                            status: TaskStatus::Failed,
                            error: Some(format!("proving task failed: {}", e)),
                            ..Default::default()
                        }
                    }
                };
            } else {
                return QueryTaskResponse {
                    task_id: req.task_id,
                    status: TaskStatus::Proving,
                    ..Default::default()
                };
            }
        }
        // If no handle is found
        QueryTaskResponse {
            task_id: req.task_id,
            status: TaskStatus::Failed,
            error: Some("no proving task is running".to_string()),
            ..Default::default()
        }
    }
}

static GLOBAL_ASSET_URLS: LazyLock<HashMap<String, HashMap<String, url::Url>>> =
    LazyLock::new(|| {
        const ASSETS_JSON: &str = include_str!("../assets_url_preset.json");
        serde_json::from_str(ASSETS_JSON).expect("Failed to parse assets_url_preset.json")
    });

impl LocalProver {
    pub fn new(mut config: LocalProverConfig) -> Self {
        for (fork_name, circuit_config) in config.circuits.iter_mut() {
            // validate each base url
            circuit_config.location_data.validate().unwrap();
            let mut template_url_mapping = GLOBAL_ASSET_URLS
                .get(&fork_name.to_lowercase())
                .cloned()
                .unwrap_or_default();

            // apply default settings in template
            for (key, url) in circuit_config.location_data.asset_detours.drain() {
                template_url_mapping.insert(key, url);
            }

            circuit_config.location_data.asset_detours = template_url_mapping;

            // validate each detours url
            for url in circuit_config.location_data.asset_detours.values() {
                assert!(
                    url.path().ends_with('/'),
                    "url {} must be end with /",
                    url.as_str()
                );
            }
        }

        Self {
            config,
            next_task_id: 0,
            current_task: None,
            handlers: HashMap::new(),
        }
    }

    async fn do_prove(&mut self, req: ProveRequest) -> Result<ProveResponse> {
        self.next_task_id += 1;
        let duration = SystemTime::now().duration_since(UNIX_EPOCH).unwrap();
        let created_at = duration.as_secs() as f64 + duration.subsec_nanos() as f64 * 1e-9;

        let prover_task = UniversalHandler::get_task_from_input(&req.input)?;
        if prover_task.use_openvm_13 {
            eyre::bail!("prover do not support snark params base on openvm 13");
        }
        let mut prover_task: ProvingTask = prover_task.into();
        let vk = hex::encode(&prover_task.vk);

        let parent_handler = self
            .get_or_load_handler(&req.hard_fork_name, req.proof_type, &vk)
            .await?;

        // OpenVM v2+ aggregation circuits (batch/bundle) need deferral enabled
        // using their immediate child circuit's prover, plus input commits/defersal
        // inputs derived from the child proofs.
        let deferral = match req.proof_type {
            ProofType::Batch | ProofType::Bundle => {
                let child_type = match req.proof_type {
                    ProofType::Batch => ProofType::Chunk,
                    ProofType::Bundle => ProofType::Batch,
                    _ => unreachable!(),
                };
                let child_vk = self
                    .config
                    .circuits
                    .get(&req.hard_fork_name)
                    .and_then(|c| c.child_vk(req.proof_type, &vk, child_type))
                    .ok_or_else(|| {
                        eyre::eyre!(
                            "missing child circuit vk for {:?} in fork {}",
                            child_type,
                            req.hard_fork_name
                        )
                    })?
                    .clone();
                // Handlers are cached by vk: if a misconfigured child_circuit_vks
                // maps the child to the same vk, get_or_load_handler returns the
                // same handler and the second .lock().await below deadlocks
                // silently. Fail fast instead.
                if child_vk == vk {
                    eyre::bail!(
                        "child_circuit_vks misconfigured for fork {}: child vk of {:?} equals its own vk",
                        req.hard_fork_name,
                        req.proof_type
                    );
                }
                let child_handler = self
                    .get_or_load_handler(&req.hard_fork_name, child_type, &child_vk)
                    .await?;

                // A bundle's child (batch) must itself have deferral-over-chunk
                // initialized: the bundle verify circuit needs the batch prover's
                // def_hook_commit, which only exists after the batch prover's own
                // enable_deferral ran (OpenVM v2+). Without it the bundle prover
                // panics with "def_hook_commit must be defined to verify child
                // proof with deferrals".
                if req.proof_type == ProofType::Bundle {
                    let grandchild_vk = self
                        .config
                        .circuits
                        .get(&req.hard_fork_name)
                        .and_then(|c| c.child_vk(req.proof_type, &vk, ProofType::Chunk))
                        .ok_or_else(|| {
                            eyre::eyre!("missing chunk circuit vk for fork {}", req.hard_fork_name)
                        })?
                        .clone();
                    // Same double-lock guard as above, for the batch-over-chunk pair.
                    if grandchild_vk == child_vk {
                        eyre::bail!(
                            "child_circuit_vks misconfigured for fork {}: chunk vk equals batch vk",
                            req.hard_fork_name
                        );
                    }
                    let grandchild_handler = self
                        .get_or_load_handler(&req.hard_fork_name, ProofType::Chunk, &grandchild_vk)
                        .await?;
                    let mut child_guard = child_handler.lock().await;
                    let mut grandchild_guard = grandchild_handler.lock().await;
                    child_guard.enable_deferral(&grandchild_guard)?;
                    // The grandchild (chunk) SDK was only needed to initialize the
                    // batch prover's deferral hook; release its GPU proving keys
                    // before the bundle STARK/SNARK phase (see UniversalHandler::reset).
                    grandchild_guard.reset();
                }

                let mut parent_guard = parent_handler.lock().await;
                let mut child_guard = child_handler.lock().await;
                parent_guard.enable_deferral(&child_guard)?;

                let child_agg_vk = child_guard
                    .agg_vk()
                    .map_err(|e| eyre::eyre!("failed to get child agg vk: {e}"))?;
                // The child SDK is no longer needed once deferral is configured on
                // the parent and the (file-based) child agg vk is extracted; release
                // its GPU proving keys before proving (see UniversalHandler::reset).
                child_guard.reset();
                let cached_commit = parent_guard
                    .deferral_cached_commit()
                    .map_err(|e| eyre::eyre!("failed to get parent deferral cached commit: {e}"))?;

                let child_proofs: Vec<&StarkProof> = prover_task.aggregated_proofs.iter().collect();
                let (input_commits, def_inputs, def_states) =
                    crate::deferral::compute_deferral_data(
                        &child_agg_vk,
                        cached_commit,
                        &child_proofs,
                    )?;
                prover_task.input_commits = input_commits;

                // locks are released here
                Some((def_inputs, def_states))
            }
            _ => None,
        };

        let handle = Handle::current();
        let is_evm = req.proof_type == ProofType::Bundle;
        let task_handle = tokio::task::spawn_blocking(move || {
            handle.block_on(async {
                let mut guard = parent_handler.lock().await;
                match deferral {
                    Some((def_inputs, def_states)) => guard.get_proof_data_with_deferral(
                        &prover_task,
                        is_evm,
                        &def_inputs,
                        &def_states,
                    ),
                    None => guard.get_proof_data(&prover_task, is_evm),
                }
            })
        });
        self.current_task = Some(task_handle);

        Ok(ProveResponse {
            task_id: self.next_task_id.to_string(),
            proof_type: req.proof_type,
            circuit_version: req.circuit_version,
            hard_fork_name: req.hard_fork_name,
            status: TaskStatus::Proving,
            created_at,
            input: Some(req.input),
            ..Default::default()
        })
    }

    /// Load a handler for the given fork/proof-type/vk, reusing a cached one if available.
    async fn get_or_load_handler(
        &mut self,
        fork_name: &str,
        proof_type: ProofType,
        vk: &str,
    ) -> Result<Arc<Mutex<UniversalHandler>>> {
        if let Some(handler) = self.handlers.get(vk) {
            return Ok(handler.clone());
        }

        let base_config = self
            .config
            .circuits
            .get(fork_name)
            .ok_or_else(|| eyre::eyre!("coordinator sent unexpected forkname {}", fork_name))?;
        // Tasks of one release follow those of another (the switch to validium), and a handler
        // holds about 10 GB of host memory: drop the other releases' handlers before loading.
        for other in base_config.other_release_vks(vk) {
            if self.handlers.remove(other).is_some() {
                println!(
                    "dropped the handler of vk {other}: it belongs to another release than vk {vk}"
                );
            }
        }
        let url_base = if let Some(url) = base_config.location_data.asset_detours.get(vk) {
            url.clone()
        } else {
            base_config.location_data.gen_asset_url(vk, proof_type)?
        };
        let asset_path = base_config
            .location_data
            .get_asset(vk, &url_base, &base_config.workspace_path)
            .await?;
        let handler = Arc::new(Mutex::new(UniversalHandler::new(&asset_path)?));
        self.handlers.insert(vk.to_string(), handler.clone());
        Ok(handler)
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn config(json: &str) -> CircuitConfig {
        serde_json::from_str(json).expect("circuit config")
    }

    #[test]
    fn child_vk_follows_the_release_of_the_task() {
        let c = config(
            r#"{
                "workspace_path": "w",
                "base_url": "https://example.com/releases/v2/",
                "child_circuit_vks": {"1": "chunk2", "2": "batch2"},
                "releases": [
                    {"1": "chunk1", "2": "batch1", "3": "bundle1"},
                    {"1": "chunk2", "2": "batch2", "3": "bundle2"}
                ]
            }"#,
        );
        assert_eq!(
            c.child_vk(ProofType::Batch, "batch1", ProofType::Chunk)
                .unwrap(),
            "chunk1"
        );
        assert_eq!(
            c.child_vk(ProofType::Bundle, "bundle1", ProofType::Batch)
                .unwrap(),
            "batch1"
        );
        assert_eq!(
            c.child_vk(ProofType::Bundle, "bundle1", ProofType::Chunk)
                .unwrap(),
            "chunk1"
        );
        assert_eq!(
            c.child_vk(ProofType::Bundle, "bundle2", ProofType::Batch)
                .unwrap(),
            "batch2"
        );
        // a VK of no listed release falls back to child_circuit_vks
        assert_eq!(
            c.child_vk(ProofType::Batch, "other", ProofType::Chunk)
                .unwrap(),
            "chunk2"
        );
    }

    #[test]
    fn other_release_vks_are_those_of_the_other_releases() {
        let c = config(
            r#"{
                "workspace_path": "w",
                "base_url": "https://example.com/releases/v2/",
                "releases": [
                    {"1": "chunk1", "2": "batch1", "3": "bundle1"},
                    {"1": "chunk2", "2": "batch2", "3": "bundle"},
                    {"1": "chunk3", "2": "batch3", "3": "bundle"}
                ]
            }"#,
        );
        let mut others = c.other_release_vks("batch1");
        others.sort();
        assert_eq!(others, ["batch2", "batch3", "bundle", "chunk2", "chunk3"]);
        // a VK that two releases share is never dropped for either of them
        let mut others = c.other_release_vks("chunk2");
        others.sort();
        assert_eq!(others, ["batch1", "batch3", "bundle1", "chunk1", "chunk3"]);
        // a VK that two releases hold keeps both releases
        let mut others = c.other_release_vks("bundle");
        others.sort();
        assert_eq!(others, ["batch1", "bundle1", "chunk1"]);
        // no release holds the VK: nothing to drop
        assert!(c.other_release_vks("unknown").is_empty());
    }

    #[test]
    fn child_vk_without_releases_is_unchanged() {
        let c = config(
            r#"{
                "workspace_path": "w",
                "base_url": "https://example.com/releases/v1/",
                "child_circuit_vks": {"1": "chunk1", "2": "batch1"}
            }"#,
        );
        assert!(c.releases.is_empty());
        assert_eq!(
            c.child_vk(ProofType::Bundle, "any", ProofType::Batch)
                .unwrap(),
            "batch1"
        );
        assert_eq!(
            c.child_vk(ProofType::Batch, "any", ProofType::Chunk)
                .unwrap(),
            "chunk1"
        );
    }
}
