// Import only missing demo releases. User-created or edited workflows are preserved.
// Credentials are generated inside a private tmpfs directory and never logged.
import { readFileSync, writeFileSync, mkdtempSync, rmSync } from 'node:fs';
import { spawnSync } from 'node:child_process';

process.umask(0o077);
const temporary = mkdtempSync('/tmp/orchestrator-n8n-');
function cli(args) {
  const result = spawnSync('n8n', args, { stdio: 'inherit' });
  if (result.status !== 0) throw new Error(`n8n ${args[0]} failed`);
}
try {
  const workflows = JSON.parse(readFileSync('/opt/orchestrator/workflows/research-v1.json', 'utf8'));
  const exported = `${temporary}/existing.json`;
  const exportedResult = spawnSync('n8n', ['export:workflow', '--all', `--output=${exported}`], { encoding: 'utf8' });
  const emptyDatabase = exportedResult.status === 1 &&
    `${exportedResult.stdout}\n${exportedResult.stderr}`.includes('No workflows found with specified filters');
  if (exportedResult.status !== 0 && !emptyDatabase) throw new Error('Could not inspect existing n8n workflows');
  const existing = new Set((emptyDatabase ? [] : JSON.parse(readFileSync(exported, 'utf8'))).map(item => item.id));
  const credentials = [
    { id: 'orchMcpBearerV1', name: 'Orchestrator MCP v1', type: 'httpBearerAuth',
      data: { token: process.env.N8N_MCP_TOKEN } },
    { id: 'orchWebhookV1', name: 'Orchestrator Webhook v1', type: 'httpHeaderAuth',
      data: { name: 'Authorization', value: `Bearer ${process.env.N8N_WEBHOOK_TOKEN}` } },
  ];
  if (!process.env.N8N_MCP_TOKEN || !process.env.N8N_WEBHOOK_TOKEN) {
    throw new Error('Missing n8n integration credentials');
  }
  const tavily = Boolean(process.env.TAVILY_API_KEY);
  if (tavily) {
    credentials.push({ id: 'orchTavilyV1', name: 'Tavily API', type: 'httpBearerAuth',
      data: { token: process.env.TAVILY_API_KEY } });
  }
  const credentialsPath = `${temporary}/credentials.json`;
  writeFileSync(credentialsPath, JSON.stringify(credentials), { mode: 0o600 });
  cli(['import:credentials', `--input=${credentialsPath}`]);
  rmSync(credentialsPath);
  const missing = workflows.filter(item => !existing.has(item.id));
  if (missing.length) {
    const workflowPath = `${temporary}/workflows.json`;
    writeFileSync(workflowPath, JSON.stringify(missing), { mode: 0o600 });
    cli(['import:workflow', `--input=${workflowPath}`]);
    for (const workflow of missing) cli(['publish:workflow', `--id=${workflow.id}`]);
  }
  // Imported as a draft only: publishing needs an AWS credential the operator adds in the editor.
  const bedrock = JSON.parse(readFileSync('/opt/orchestrator/workflows/research-bedrock-v1.json', 'utf8'))
    .filter(item => !existing.has(item.id));
  if (bedrock.length) {
    const bedrockPath = `${temporary}/bedrock.json`;
    writeFileSync(bedrockPath, JSON.stringify(bedrock), { mode: 0o600 });
    cli(['import:workflow', `--input=${bedrockPath}`]);
  }
  // Without TAVILY_API_KEY the fintech tools stay unpublished drafts.
  const fintech = JSON.parse(readFileSync('/opt/orchestrator/workflows/fintech-v2.json', 'utf8'))
    .filter(item => !existing.has(item.id));
  if (fintech.length) {
    const fintechPath = `${temporary}/fintech.json`;
    writeFileSync(fintechPath, JSON.stringify(fintech), { mode: 0o600 });
    cli(['import:workflow', `--input=${fintechPath}`]);
    if (tavily) for (const workflow of fintech) cli(['publish:workflow', `--id=${workflow.id}`]);
  }
  const imported = missing.length + bedrock.length + fintech.length;
  console.log(`n8n demo release v1 ready; imported ${imported} missing workflows, preserved existing workflows.`);
} finally {
  rmSync(temporary, { recursive: true, force: true });
}
