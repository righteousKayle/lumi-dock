use agent_core::engine::mock::MockEngine;
use agent_core::engine::obs::ObsWs5Engine;
use agent_core::engine::CaptureEngine;
use agent_core::local_api::serve_local_admin;
use agent_core::mdns::discover_hubs;
use agent_core::protocol::new_id;
use agent_core::runtime::AgentRuntime;
use agent_core::store::AgentStore;
use clap::{Parser, Subcommand};
use std::net::SocketAddr;
use std::path::PathBuf;
use std::sync::Arc;
use std::time::{Duration, Instant};
use tokio::sync::mpsc;
use tracing::{error, info};

#[derive(Parser)]
#[command(name = "lumi-agent", about = "lumi-dock recording device agent (headless/CLI daemon)")]
struct Cli {
    #[command(subcommand)]
    command: Commands,
}

#[derive(Subcommand)]
enum Commands {
    /// Run the recording agent daemon + 127.0.0.1 local authorization web UI
    Run {
        /// Capture engine backend: native | mock | obs
        #[arg(long, default_value = "native", value_parser = ["native", "mock", "obs", "obs_ws5"])]
        engine: String,

        /// OBS WebSocket 5.x URL (only used when --engine=obs; credentials stay local)
        #[arg(long, default_value = "ws://127.0.0.1:4455")]
        obs_url: String,

        /// OBS WebSocket 5.x password (kept strictly local on this machine)
        #[arg(long, default_value = "")]
        obs_password: String,

        /// Loopback-only address for local pairing, authorization, and emergency stop UI
        #[arg(long, default_value = "127.0.0.1:17443")]
        local_addr: SocketAddr,

        /// Directory for agent SQLite database
        #[arg(long, default_value = "./data/agent")]
        data_dir: PathBuf,

        /// Directory for local original recording files (kept by default)
        #[arg(long, default_value = "./data/agent/recordings")]
        recordings_dir: PathBuf,

        /// Human-friendly device display name
        #[arg(long, default_value = "lumi-agent")]
        name: String,

        /// Optional fixed deviceId on first initialization
        #[arg(long)]
        device_id: Option<String>,

        /// Optional one-shot Hub URL to pair on startup (requires --pair-code)
        #[arg(long)]
        pair_hub: Option<String>,

        /// Optional 6-digit pairing code to pair immediately on startup
        #[arg(long)]
        pair_code: Option<String>,

        /// Optional expected Hub TLS SHA-256 fingerprint to verify during startup pairing
        #[arg(long)]
        pair_fingerprint: Option<String>,
    },
    /// Discover lumi-dock Hubs on the local network via mDNS
    Discover {
        #[arg(long, default_value_t = 3)]
        timeout_secs: u64,
    },
}

#[tokio::main]
async fn main() {
    tracing_subscriber::fmt()
        .with_env_filter(
            tracing_subscriber::EnvFilter::try_from_default_env()
                .unwrap_or_else(|_| tracing_subscriber::EnvFilter::new("info")),
        )
        .init();

    let cli = Cli::parse();
    match cli.command {
        Commands::Discover { timeout_secs } => {
            let hubs = discover_hubs(Duration::from_secs(timeout_secs));
            println!("{}", serde_json::to_string_pretty(&hubs).unwrap());
        }
        Commands::Run {
            engine,
            obs_url,
            obs_password,
            local_addr,
            data_dir,
            recordings_dir,
            name,
            device_id,
            pair_hub,
            pair_code,
            pair_fingerprint,
        } => {
            let boot = Instant::now();
            let store = Arc::new(
                AgentStore::open(&data_dir.join("agent.db")).expect("open agent sqlite store"),
            );
            let dev_id = device_id.unwrap_or_else(|| new_id("dev"));
            let ident = store
                .load_or_init_identity(&dev_id, &name)
                .expect("init agent identity");

            let (ev_tx, ev_rx) = mpsc::unbounded_channel();
            let capture_engine: Arc<dyn CaptureEngine> = match engine.as_str() {
                "obs" | "obs_ws5" => ObsWs5Engine::new(obs_url, obs_password, boot, ev_tx),
                "native" => agent_core::engine::native::NativeEngine::new(recordings_dir, boot, ev_tx),
                _ => Arc::new(MockEngine::new(
                    recordings_dir,
                    boot,
                    ev_tx,
                    &ident.display_name,
                )),
            };

            let runtime = AgentRuntime::new(store, capture_engine, boot, ev_rx);

            // Optional startup pairing via CLI flags
            if let (Some(hub_url), Some(code)) = (pair_hub, pair_code) {
                match runtime
                    .confirm_pair(&hub_url, &code, pair_fingerprint, Some(name.clone()))
                    .await
                {
                    Ok(res) => info!(
                        "[agent] paired with Hub {} (deviceId={}, SAS={})",
                        res.hub_id, res.device_id, res.sas_code
                    ),
                    Err(e) => error!("[agent] startup pairing failed: {}", e),
                }
            }

            let local_rt = runtime.clone();
            tokio::spawn(async move {
                if let Err(e) = serve_local_admin(local_addr, local_rt).await {
                    error!("[agent] local admin error: {}", e);
                    std::process::exit(1);
                }
            });

            info!(
                "lumi-agent started (deviceId={}, engine={}, localUI=http://{})",
                ident.device_id, engine, local_addr
            );

            let _ = tokio::signal::ctrl_c().await;
            let _ = runtime.local_stop_all().await;
            info!("[agent] shutting down cleanly...");
        }
    }
}
