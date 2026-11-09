use axum::{routing::get, Router};
use orchestrator_executor::{proto::executor_server::ExecutorServer, BoundedExecutor, Config};
use reqwest::Url;
use std::{env, net::SocketAddr, time::Duration};
use tokio::sync::watch;
use tonic::transport::Server;

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    // Fixed level keeps HTTP transport debug logging from exposing signed URLs.
    tracing_subscriber::fmt()
        .json()
        .with_max_level(tracing::Level::INFO)
        .init();
    let config = Config {
        control_url: Url::parse(
            &env::var("CONTROL_URL").unwrap_or_else(|_| "http://api:8080".into()),
        )?,
        control_token: env::var("EXECUTOR_CONTROL_TOKEN")?,
        executor_token: env::var("EXECUTOR_TOKEN")?,
        upload_allowed_host: env::var("UPLOAD_ALLOWED_HOST")
            .unwrap_or_else(|_| "object-store:9000".into()),
        mcp_allowed_origins: env::var("MCP_ALLOWED_ORIGINS")
            .unwrap_or_else(|_| "http://n8n:5678".into())
            .split(',')
            .filter(|value| !value.trim().is_empty())
            .map(|value| Url::parse(value.trim()))
            .collect::<Result<Vec<_>, _>>()?,
    };
    let executor = BoundedExecutor::new(config)?;
    let grpc_bind: SocketAddr = env::var("EXECUTOR_BIND")
        .unwrap_or_else(|_| "0.0.0.0:50051".into())
        .parse()?;
    let health_bind: SocketAddr = env::var("HEALTH_BIND")
        .unwrap_or_else(|_| "0.0.0.0:8092".into())
        .parse()?;
    let listener = tokio::net::TcpListener::bind(health_bind).await?;
    let (shutdown_tx, mut grpc_shutdown) = watch::channel(false);
    let mut health_shutdown = grpc_shutdown.clone();
    tokio::spawn(async move {
        shutdown_signal().await;
        let _ = shutdown_tx.send(true);
    });
    let health = axum::serve(
        listener,
        Router::new().route("/healthz", get(|| async { "ok\n" })),
    )
    .with_graceful_shutdown(async move {
        let _ = health_shutdown.changed().await;
    });
    let grpc = Server::builder()
        .timeout(Duration::from_secs(60))
        .concurrency_limit_per_connection(32)
        .add_service(
            ExecutorServer::new(executor)
                .max_decoding_message_size(4096)
                .max_encoding_message_size(256 * 1024),
        )
        .serve_with_shutdown(grpc_bind, async move {
            let _ = grpc_shutdown.changed().await;
        });
    tracing::info!(%grpc_bind, %health_bind, "bounded artifact and MCP executor listening");
    let grpc_task = async {
        grpc.await
            .map_err(|error| -> Box<dyn std::error::Error> { Box::new(error) })
    };
    let health_task = async {
        health
            .await
            .map_err(|error| -> Box<dyn std::error::Error> { Box::new(error) })
    };
    tokio::try_join!(grpc_task, health_task)?;
    Ok(())
}

async fn shutdown_signal() {
    #[cfg(unix)]
    {
        let mut terminate =
            tokio::signal::unix::signal(tokio::signal::unix::SignalKind::terminate())
                .expect("install SIGTERM handler");
        tokio::select! {
            _ = tokio::signal::ctrl_c() => {},
            _ = terminate.recv() => {},
        }
    }
    #[cfg(not(unix))]
    {
        let _ = tokio::signal::ctrl_c().await;
    }
}
