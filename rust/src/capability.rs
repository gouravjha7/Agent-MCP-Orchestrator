use super::{mcp, BoundedExecutor, OperationIdentity};
use crate::proto::{CapabilityResponse, ExecuteRequest};
use serde::{Deserialize, Serialize};
use serde_json::Value;
use tonic::Status;

#[derive(Deserialize)]
#[serde(tag = "state", rename_all = "lowercase", deny_unknown_fields)]
enum Claim {
    Execute {
        kind: String,
        endpoint: String,
        protocol_version: String,
        bearer_token: String,
        capability_id: String,
        arguments: Value,
    },
    Completed {
        outcome: String,
        result: Value,
        #[serde(default)]
        error_code: String,
    },
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Receipt {
    state: String,
    outcome: String,
    result: Value,
    #[serde(default)]
    error_code: String,
}

#[derive(Serialize)]
struct Complete<'a> {
    run_id: &'a str,
    action_digest: &'a str,
    outcome: &'a str,
    result: &'a Value,
    error_code: &'a str,
}

impl BoundedExecutor {
    pub(super) async fn execute_capability_inner(
        &self,
        input: ExecuteRequest,
    ) -> Result<CapabilityResponse, Status> {
        let claim: Claim = self
            .control_post_route(
                "capability-operations",
                &input.operation_id,
                "claim",
                &OperationIdentity {
                    run_id: &input.run_id,
                    action_digest: &input.action_digest,
                },
            )
            .await?;
        let (outcome, result, error_code) = match claim {
            Claim::Completed {
                outcome,
                result,
                error_code,
            } => (outcome, result, error_code),
            Claim::Execute {
                kind,
                endpoint,
                protocol_version,
                bearer_token,
                capability_id,
                arguments,
            } => {
                // Control atomically grants one attempt. Once granted, this executor
                // never retries tools/call, even if the result is lost in transit.
                let spec = mcp::CallSpec {
                    kind,
                    endpoint,
                    protocol_version,
                    bearer_token,
                    capability_id,
                    arguments,
                };
                let invocation = mcp::invoke(
                    &spec,
                    &self.config.mcp_allowed_origins,
                    &[&self.config.control_token, &self.config.executor_token],
                )
                .await;
                let receipt: Receipt = self
                    .control_post_route(
                        "capability-operations",
                        &input.operation_id,
                        "complete",
                        &Complete {
                            run_id: &input.run_id,
                            action_digest: &input.action_digest,
                            outcome: invocation.outcome,
                            result: &invocation.result,
                            error_code: invocation.error_code,
                        },
                    )
                    .await?;
                if receipt.state != "completed"
                    || receipt.outcome != invocation.outcome
                    || receipt.result != invocation.result
                    || (!receipt.error_code.is_empty()
                        && receipt.error_code != invocation.error_code)
                {
                    return Err(Status::data_loss("capability completion receipt mismatch"));
                }
                (receipt.outcome, receipt.result, receipt.error_code)
            }
        };
        if !matches!(outcome.as_str(), "SUCCEEDED" | "FAILED" | "UNKNOWN")
            || error_code.len() > 100
            || !error_code
                .bytes()
                .all(|b| b.is_ascii_alphanumeric() || b == b'_' || b == b'-')
            || !result.is_object()
            || mcp::contains_secret(
                &result,
                &[&self.config.control_token, &self.config.executor_token],
            )
        {
            return Err(Status::data_loss("capability receipt is invalid"));
        }
        let result_json = serde_json::to_string(&result)
            .map_err(|_| Status::data_loss("capability receipt is invalid"))?;
        if result_json.len() > mcp::MAX_RESULT_BYTES {
            return Err(Status::resource_exhausted(
                "capability result exceeds bounds",
            ));
        }
        Ok(CapabilityResponse {
            operation_id: input.operation_id,
            status: outcome,
            result_json,
        })
    }
}

#[cfg(test)]
mod tests;
