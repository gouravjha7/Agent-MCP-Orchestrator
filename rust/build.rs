fn main() -> Result<(), Box<dyn std::error::Error>> {
    std::env::set_var("PROTOC", protoc_bin_vendored::protoc_bin_path()?);
    tonic_build::configure()
        .build_client(false)
        .compile_protos(
            &["../contracts/proto/executor/v1/executor.proto"],
            &["../contracts/proto"],
        )?;
    println!("cargo:rerun-if-changed=../contracts/proto/executor/v1/executor.proto");
    Ok(())
}
