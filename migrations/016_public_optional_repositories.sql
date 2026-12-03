-- Explicit operator upgrade for public SOP instructions.
-- Each statement changes only an unchanged original field; operator edits are preserved.
SET NAMES utf8mb4;
START TRANSACTION;
UPDATE generic_templates
SET payload = JSON_SET(payload, '$.Agents[0].taskPrompt', CAST('{"role": "Clarify Requirements", "objective": "Complete the work for this node and deliver the artifacts.", "inputs": ["Task requirement: {{input}}", "Repository context: {{repository}}"]}' AS JSON)), updated_at = UTC_TIMESTAMP()
WHERE id = 'generic-backend-delivery' AND JSON_EXTRACT(payload, '$.Agents[0].taskPrompt') IS NULL AND JSON_UNQUOTE(JSON_EXTRACT(payload, '$.Agents[0].id')) = 'generic-backend-delivery-clarify';
UPDATE generic_templates
SET payload = JSON_SET(payload, '$.Agents[1].taskPrompt', CAST('{"role": "Design Solution", "objective": "Complete the work for this node and deliver the artifacts.", "inputs": ["Task requirement: {{input}}", "Repository context: {{repository}}"]}' AS JSON)), updated_at = UTC_TIMESTAMP()
WHERE id = 'generic-backend-delivery' AND JSON_EXTRACT(payload, '$.Agents[1].taskPrompt') IS NULL AND JSON_UNQUOTE(JSON_EXTRACT(payload, '$.Agents[1].id')) = 'generic-backend-delivery-design';
UPDATE generic_templates
SET payload = JSON_SET(payload, '$.Agents[2].taskPrompt', CAST('{"role": "Implement", "objective": "Complete the work for this node and deliver the artifacts.", "inputs": ["Task requirement: {{input}}", "Repository context: {{repository}}"]}' AS JSON)), updated_at = UTC_TIMESTAMP()
WHERE id = 'generic-backend-delivery' AND JSON_EXTRACT(payload, '$.Agents[2].taskPrompt') IS NULL AND JSON_UNQUOTE(JSON_EXTRACT(payload, '$.Agents[2].id')) = 'generic-backend-delivery-implement';
UPDATE generic_templates
SET payload = JSON_SET(payload, '$.Agents[3].taskPrompt', CAST('{"role": "Independent Review", "objective": "Complete the work for this node and deliver the artifacts.", "inputs": ["Task requirement: {{input}}", "Repository context: {{repository}}"]}' AS JSON)), updated_at = UTC_TIMESTAMP()
WHERE id = 'generic-backend-delivery' AND JSON_EXTRACT(payload, '$.Agents[3].taskPrompt') IS NULL AND JSON_UNQUOTE(JSON_EXTRACT(payload, '$.Agents[3].id')) = 'generic-backend-delivery-review';
UPDATE generic_templates
SET payload = JSON_SET(payload, '$.Agents[4].taskPrompt', CAST('{"role": "Test and Verify", "objective": "Complete the work for this node and deliver the artifacts.", "inputs": ["Task requirement: {{input}}", "Repository context: {{repository}}"]}' AS JSON)), updated_at = UTC_TIMESTAMP()
WHERE id = 'generic-backend-delivery' AND JSON_EXTRACT(payload, '$.Agents[4].taskPrompt') IS NULL AND JSON_UNQUOTE(JSON_EXTRACT(payload, '$.Agents[4].id')) = 'generic-backend-delivery-test';
UPDATE generic_templates
SET payload = JSON_SET(payload, '$.Agents[5].taskPrompt', CAST('{"role": "Delivery Summary", "objective": "Complete the work for this node and deliver the artifacts.", "inputs": ["Task requirement: {{input}}", "Repository context: {{repository}}"]}' AS JSON)), updated_at = UTC_TIMESTAMP()
WHERE id = 'generic-backend-delivery' AND JSON_EXTRACT(payload, '$.Agents[5].taskPrompt') IS NULL AND JSON_UNQUOTE(JSON_EXTRACT(payload, '$.Agents[5].id')) = 'generic-backend-delivery-deliver';
UPDATE generic_templates
SET payload = JSON_SET(payload, '$.Agents[1].instructions', 'Domain: backend services, data, and APIs. Read the confirmed requirements and available code; write a minimal design, interface impact, risks, and verification plan to design.md. New projects without a bound repository may be designed and implemented in the task workspace; changes to existing systems or defect fixes require the relevant source—if missing, block clearly and ask for it.'), updated_at = UTC_TIMESTAMP()
WHERE id = 'generic-backend-delivery' AND JSON_UNQUOTE(JSON_EXTRACT(payload, '$.Agents[1].instructions')) = '工作领域：后端服务、数据与 API。阅读已确认需求及现有代码，写出最小实现方案、接口影响、风险与验证计划到 design.md。';
UPDATE generic_templates
SET payload = JSON_SET(payload, '$.Agents[5].instructions', 'Domain: backend services, data, and APIs. Reconcile stage artifacts and verification evidence; write what was completed, real test results, known limits, and a deliverables list to delivery.md. Without a bound repository, deliver workspace source and reports—no Git token needed; create a PR only when the user explicitly asks and a target GitHub repository with credentials is configured—never merge yourself.'), updated_at = UTC_TIMESTAMP()
WHERE id = 'generic-backend-delivery' AND JSON_UNQUOTE(JSON_EXTRACT(payload, '$.Agents[5].instructions')) = '工作领域：后端服务、数据与 API。核对各阶段证据与代码 diff，将实际完成内容、测试结果、已知限制及交付物清单写到 delivery.md。通过已配置的 GitHub MCP 创建 PR（仅当任务明确要求）；不得自行合并 PR。';
UPDATE generic_templates
SET payload = JSON_SET(payload, '$.Rules[0].content', 'Read repository constraints and clarify scope first; change only files the task needs. Never leak credentials or fabricate test/delivery evidence. Use the project''s existing build and test commands; report real results and limits. Review the diff before opening a PR; do not merge the default branch without task authorization. Repository binding is optional: without one, create the new project in the task workspace and deliver source and reports; changes to existing systems or defect fixes require the relevant code—if missing, block clearly and ask for it. Do not push or open a PR without a target repository and credentials.'), updated_at = UTC_TIMESTAMP()
WHERE id = 'generic-backend-delivery' AND JSON_UNQUOTE(JSON_EXTRACT(payload, '$.Rules[0].content')) = '先阅读仓库约束并明确范围；只修改任务所需文件。不得泄露凭据，不得伪造测试或交付证据。使用项目现有构建与测试命令，报告真实结果与限制。发布 PR 前检查 diff；未经任务授权不得合并主分支。';
UPDATE generic_templates
SET payload = JSON_SET(payload, '$.Agents[0].taskPrompt', CAST('{"role": "Clarify Requirements", "objective": "Complete the work for this node and deliver the artifacts.", "inputs": ["Task requirement: {{input}}", "Repository context: {{repository}}"]}' AS JSON)), updated_at = UTC_TIMESTAMP()
WHERE id = 'generic-frontend-delivery' AND JSON_EXTRACT(payload, '$.Agents[0].taskPrompt') IS NULL AND JSON_UNQUOTE(JSON_EXTRACT(payload, '$.Agents[0].id')) = 'generic-frontend-delivery-clarify';
UPDATE generic_templates
SET payload = JSON_SET(payload, '$.Agents[1].taskPrompt', CAST('{"role": "Design Solution", "objective": "Complete the work for this node and deliver the artifacts.", "inputs": ["Task requirement: {{input}}", "Repository context: {{repository}}"]}' AS JSON)), updated_at = UTC_TIMESTAMP()
WHERE id = 'generic-frontend-delivery' AND JSON_EXTRACT(payload, '$.Agents[1].taskPrompt') IS NULL AND JSON_UNQUOTE(JSON_EXTRACT(payload, '$.Agents[1].id')) = 'generic-frontend-delivery-design';
UPDATE generic_templates
SET payload = JSON_SET(payload, '$.Agents[2].taskPrompt', CAST('{"role": "Implement", "objective": "Complete the work for this node and deliver the artifacts.", "inputs": ["Task requirement: {{input}}", "Repository context: {{repository}}"]}' AS JSON)), updated_at = UTC_TIMESTAMP()
WHERE id = 'generic-frontend-delivery' AND JSON_EXTRACT(payload, '$.Agents[2].taskPrompt') IS NULL AND JSON_UNQUOTE(JSON_EXTRACT(payload, '$.Agents[2].id')) = 'generic-frontend-delivery-implement';
UPDATE generic_templates
SET payload = JSON_SET(payload, '$.Agents[3].taskPrompt', CAST('{"role": "Independent Review", "objective": "Complete the work for this node and deliver the artifacts.", "inputs": ["Task requirement: {{input}}", "Repository context: {{repository}}"]}' AS JSON)), updated_at = UTC_TIMESTAMP()
WHERE id = 'generic-frontend-delivery' AND JSON_EXTRACT(payload, '$.Agents[3].taskPrompt') IS NULL AND JSON_UNQUOTE(JSON_EXTRACT(payload, '$.Agents[3].id')) = 'generic-frontend-delivery-review';
UPDATE generic_templates
SET payload = JSON_SET(payload, '$.Agents[4].taskPrompt', CAST('{"role": "Test and Verify", "objective": "Complete the work for this node and deliver the artifacts.", "inputs": ["Task requirement: {{input}}", "Repository context: {{repository}}"]}' AS JSON)), updated_at = UTC_TIMESTAMP()
WHERE id = 'generic-frontend-delivery' AND JSON_EXTRACT(payload, '$.Agents[4].taskPrompt') IS NULL AND JSON_UNQUOTE(JSON_EXTRACT(payload, '$.Agents[4].id')) = 'generic-frontend-delivery-test';
UPDATE generic_templates
SET payload = JSON_SET(payload, '$.Agents[5].taskPrompt', CAST('{"role": "Delivery Summary", "objective": "Complete the work for this node and deliver the artifacts.", "inputs": ["Task requirement: {{input}}", "Repository context: {{repository}}"]}' AS JSON)), updated_at = UTC_TIMESTAMP()
WHERE id = 'generic-frontend-delivery' AND JSON_EXTRACT(payload, '$.Agents[5].taskPrompt') IS NULL AND JSON_UNQUOTE(JSON_EXTRACT(payload, '$.Agents[5].id')) = 'generic-frontend-delivery-deliver';
UPDATE generic_templates
SET payload = JSON_SET(payload, '$.Agents[1].instructions', 'Domain: frontend pages, interaction, accessibility, and responsive layout. Read the confirmed requirements and available code; write a minimal design, interface impact, risks, and verification plan to design.md. New projects without a bound repository may be designed and implemented in the task workspace; changes to existing systems or defect fixes require the relevant source—if missing, block clearly and ask for it.'), updated_at = UTC_TIMESTAMP()
WHERE id = 'generic-frontend-delivery' AND JSON_UNQUOTE(JSON_EXTRACT(payload, '$.Agents[1].instructions')) = '工作领域：前端页面、交互、可访问性与响应式。阅读已确认需求及现有代码，写出最小实现方案、接口影响、风险与验证计划到 design.md。';
UPDATE generic_templates
SET payload = JSON_SET(payload, '$.Agents[5].instructions', 'Domain: frontend pages, interaction, accessibility, and responsive layout. Reconcile stage artifacts and verification evidence; write what was completed, real test results, known limits, and a deliverables list to delivery.md. Without a bound repository, deliver workspace source and reports—no Git token needed; create a PR only when the user explicitly asks and a target GitHub repository with credentials is configured—never merge yourself.'), updated_at = UTC_TIMESTAMP()
WHERE id = 'generic-frontend-delivery' AND JSON_UNQUOTE(JSON_EXTRACT(payload, '$.Agents[5].instructions')) = '工作领域：前端页面、交互、可访问性与响应式。核对各阶段证据与代码 diff，将实际完成内容、测试结果、已知限制及交付物清单写到 delivery.md。通过已配置的 GitHub MCP 创建 PR（仅当任务明确要求）；不得自行合并 PR。';
UPDATE generic_templates
SET payload = JSON_SET(payload, '$.Rules[0].content', 'Read repository constraints and clarify scope first; change only files the task needs. Never leak credentials or fabricate test/delivery evidence. Use the project''s existing build and test commands; report real results and limits. Review the diff before opening a PR; do not merge the default branch without task authorization. Repository binding is optional: without one, create the new project in the task workspace and deliver source and reports; changes to existing systems or defect fixes require the relevant code—if missing, block clearly and ask for it. Do not push or open a PR without a target repository and credentials.'), updated_at = UTC_TIMESTAMP()
WHERE id = 'generic-frontend-delivery' AND JSON_UNQUOTE(JSON_EXTRACT(payload, '$.Rules[0].content')) = '先阅读仓库约束并明确范围；只修改任务所需文件。不得泄露凭据，不得伪造测试或交付证据。使用项目现有构建与测试命令，报告真实结果与限制。发布 PR 前检查 diff；未经任务授权不得合并主分支。';
UPDATE generic_templates
SET payload = JSON_SET(payload, '$.Agents[0].taskPrompt', CAST('{"role": "Clarify Requirements", "objective": "Complete the work for this node and deliver the artifacts.", "inputs": ["Task requirement: {{input}}", "Repository context: {{repository}}"]}' AS JSON)), updated_at = UTC_TIMESTAMP()
WHERE id = 'issue-fix-production' AND JSON_EXTRACT(payload, '$.Agents[0].taskPrompt') IS NULL AND JSON_UNQUOTE(JSON_EXTRACT(payload, '$.Agents[0].id')) = 'issue-fix-production-clarify';
UPDATE generic_templates
SET payload = JSON_SET(payload, '$.Agents[1].taskPrompt', CAST('{"role": "Design Solution", "objective": "Complete the work for this node and deliver the artifacts.", "inputs": ["Task requirement: {{input}}", "Repository context: {{repository}}"]}' AS JSON)), updated_at = UTC_TIMESTAMP()
WHERE id = 'issue-fix-production' AND JSON_EXTRACT(payload, '$.Agents[1].taskPrompt') IS NULL AND JSON_UNQUOTE(JSON_EXTRACT(payload, '$.Agents[1].id')) = 'issue-fix-production-design';
UPDATE generic_templates
SET payload = JSON_SET(payload, '$.Agents[2].taskPrompt', CAST('{"role": "Implement", "objective": "Complete the work for this node and deliver the artifacts.", "inputs": ["Task requirement: {{input}}", "Repository context: {{repository}}"]}' AS JSON)), updated_at = UTC_TIMESTAMP()
WHERE id = 'issue-fix-production' AND JSON_EXTRACT(payload, '$.Agents[2].taskPrompt') IS NULL AND JSON_UNQUOTE(JSON_EXTRACT(payload, '$.Agents[2].id')) = 'issue-fix-production-implement';
UPDATE generic_templates
SET payload = JSON_SET(payload, '$.Agents[3].taskPrompt', CAST('{"role": "Independent Review", "objective": "Complete the work for this node and deliver the artifacts.", "inputs": ["Task requirement: {{input}}", "Repository context: {{repository}}"]}' AS JSON)), updated_at = UTC_TIMESTAMP()
WHERE id = 'issue-fix-production' AND JSON_EXTRACT(payload, '$.Agents[3].taskPrompt') IS NULL AND JSON_UNQUOTE(JSON_EXTRACT(payload, '$.Agents[3].id')) = 'issue-fix-production-review';
UPDATE generic_templates
SET payload = JSON_SET(payload, '$.Agents[4].taskPrompt', CAST('{"role": "Test and Verify", "objective": "Complete the work for this node and deliver the artifacts.", "inputs": ["Task requirement: {{input}}", "Repository context: {{repository}}"]}' AS JSON)), updated_at = UTC_TIMESTAMP()
WHERE id = 'issue-fix-production' AND JSON_EXTRACT(payload, '$.Agents[4].taskPrompt') IS NULL AND JSON_UNQUOTE(JSON_EXTRACT(payload, '$.Agents[4].id')) = 'issue-fix-production-test';
UPDATE generic_templates
SET payload = JSON_SET(payload, '$.Agents[5].taskPrompt', CAST('{"role": "Delivery Summary", "objective": "Complete the work for this node and deliver the artifacts.", "inputs": ["Task requirement: {{input}}", "Repository context: {{repository}}"]}' AS JSON)), updated_at = UTC_TIMESTAMP()
WHERE id = 'issue-fix-production' AND JSON_EXTRACT(payload, '$.Agents[5].taskPrompt') IS NULL AND JSON_UNQUOTE(JSON_EXTRACT(payload, '$.Agents[5].id')) = 'issue-fix-production-deliver';
UPDATE generic_templates
SET payload = JSON_SET(payload, '$.Agents[0].instructions', 'Domain: defect root cause, reproduction, and regression. Confirm goals, scope, users, boundaries, and testable acceptance criteria; write requirement.md. Do not start coding. A repository binding is optional, but you must first obtain the user-provided code under fix and reproduction materials; if missing, list blockers and ask for them—do not invent a reproduction or claim a fix.'), updated_at = UTC_TIMESTAMP()
WHERE id = 'issue-fix-production' AND JSON_UNQUOTE(JSON_EXTRACT(payload, '$.Agents[0].instructions')) = '工作领域：缺陷根因、复现与回归。确认目标、范围、用户、边界与可测试验收标准，输出 requirement.md。不要开始编码。';
UPDATE generic_templates
SET payload = JSON_SET(payload, '$.Agents[1].instructions', 'Domain: defect root cause, reproduction, and regression. Read the confirmed requirements and available code; write a minimal design, interface impact, risks, and verification plan to design.md. New projects without a bound repository may be designed and implemented in the task workspace; changes to existing systems or defect fixes require the relevant source—if missing, block clearly and ask for it.'), updated_at = UTC_TIMESTAMP()
WHERE id = 'issue-fix-production' AND JSON_UNQUOTE(JSON_EXTRACT(payload, '$.Agents[1].instructions')) = '工作领域：缺陷根因、复现与回归。阅读已确认需求及现有代码，写出最小实现方案、接口影响、风险与验证计划到 design.md。';
UPDATE generic_templates
SET payload = JSON_SET(payload, '$.Agents[5].instructions', 'Domain: defect root cause, reproduction, and regression. Reconcile stage artifacts and verification evidence; write what was completed, real test results, known limits, and a deliverables list to delivery.md. Without a bound repository, deliver workspace source and reports—no Git token needed; create a PR only when the user explicitly asks and a target GitHub repository with credentials is configured—never merge yourself.'), updated_at = UTC_TIMESTAMP()
WHERE id = 'issue-fix-production' AND JSON_UNQUOTE(JSON_EXTRACT(payload, '$.Agents[5].instructions')) = '工作领域：缺陷根因、复现与回归。核对各阶段证据与代码 diff，将实际完成内容、测试结果、已知限制及交付物清单写到 delivery.md。通过已配置的 GitHub MCP 创建 PR（仅当任务明确要求）；不得自行合并 PR。';
UPDATE generic_templates
SET payload = JSON_SET(payload, '$.Rules[0].content', 'Read repository constraints and clarify scope first; change only files the task needs. Never leak credentials or fabricate test/delivery evidence. Use the project''s existing build and test commands; report real results and limits. Review the diff before opening a PR; do not merge the default branch without task authorization. Repository binding is optional: without one, create the new project in the task workspace and deliver source and reports; changes to existing systems or defect fixes require the relevant code—if missing, block clearly and ask for it. Do not push or open a PR without a target repository and credentials.'), updated_at = UTC_TIMESTAMP()
WHERE id = 'issue-fix-production' AND JSON_UNQUOTE(JSON_EXTRACT(payload, '$.Rules[0].content')) = '先阅读仓库约束并明确范围；只修改任务所需文件。不得泄露凭据，不得伪造测试或交付证据。使用项目现有构建与测试命令，报告真实结果与限制。发布 PR 前检查 diff；未经任务授权不得合并主分支。';
UPDATE generic_templates
SET payload = JSON_SET(payload, '$.Agents[0].taskPrompt', CAST('{"role": "Clarify Requirements", "objective": "Complete the work for this node and deliver the artifacts.", "inputs": ["Task requirement: {{input}}", "Repository context: {{repository}}"]}' AS JSON)), updated_at = UTC_TIMESTAMP()
WHERE id = 'generic-product-delivery' AND JSON_EXTRACT(payload, '$.Agents[0].taskPrompt') IS NULL AND JSON_UNQUOTE(JSON_EXTRACT(payload, '$.Agents[0].id')) = 'generic-product-delivery-clarify';
UPDATE generic_templates
SET payload = JSON_SET(payload, '$.Agents[1].taskPrompt', CAST('{"role": "Design Solution", "objective": "Complete the work for this node and deliver the artifacts.", "inputs": ["Task requirement: {{input}}", "Repository context: {{repository}}"]}' AS JSON)), updated_at = UTC_TIMESTAMP()
WHERE id = 'generic-product-delivery' AND JSON_EXTRACT(payload, '$.Agents[1].taskPrompt') IS NULL AND JSON_UNQUOTE(JSON_EXTRACT(payload, '$.Agents[1].id')) = 'generic-product-delivery-design';
UPDATE generic_templates
SET payload = JSON_SET(payload, '$.Agents[2].taskPrompt', CAST('{"role": "Independent Review", "objective": "Complete the work for this node and deliver the artifacts.", "inputs": ["Task requirement: {{input}}", "Repository context: {{repository}}"]}' AS JSON)), updated_at = UTC_TIMESTAMP()
WHERE id = 'generic-product-delivery' AND JSON_EXTRACT(payload, '$.Agents[2].taskPrompt') IS NULL AND JSON_UNQUOTE(JSON_EXTRACT(payload, '$.Agents[2].id')) = 'generic-product-delivery-review';
UPDATE generic_templates
SET payload = JSON_SET(payload, '$.Agents[3].taskPrompt', CAST('{"role": "Delivery Summary", "objective": "Complete the work for this node and deliver the artifacts.", "inputs": ["Task requirement: {{input}}", "Repository context: {{repository}}"]}' AS JSON)), updated_at = UTC_TIMESTAMP()
WHERE id = 'generic-product-delivery' AND JSON_EXTRACT(payload, '$.Agents[3].taskPrompt') IS NULL AND JSON_UNQUOTE(JSON_EXTRACT(payload, '$.Agents[3].id')) = 'generic-product-delivery-deliver';
UPDATE generic_templates
SET payload = JSON_SET(payload, '$.Workflow.description', 'Complete requirement analysis, product proposal docs, and independent acceptance; no code repository or Git token required.'), updated_at = UTC_TIMESTAMP()
WHERE id = 'generic-product-delivery' AND JSON_UNQUOTE(JSON_EXTRACT(payload, '$.Workflow.description')) = '完成需求分析、方案文档与独立验收。';
UPDATE generic_templates
SET payload = JSON_SET(payload, '$.Agents[0].instructions', 'Domain: product proposals, user scenarios, and acceptance criteria. Confirm goals, scope, user scenarios, business boundaries, and checkable acceptance criteria; write requirement.md. When information is missing, list assumptions and open questions clearly.'), updated_at = UTC_TIMESTAMP()
WHERE id = 'generic-product-delivery' AND JSON_UNQUOTE(JSON_EXTRACT(payload, '$.Agents[0].instructions')) = '工作领域：产品方案、用户场景与验收规范。确认目标、范围、用户、边界与可测试验收标准，输出 requirement.md。不要开始编码。';
UPDATE generic_templates
SET payload = JSON_SET(payload, '$.Agents[1].instructions', 'Domain: product proposals, user scenarios, and acceptance criteria. Read requirement.md; outline user journeys, feature scope, interaction flows, business rules, risks, and acceptance criteria; write the product proposal to design.md. Deliver documents only—no code repository, coding, or Git operations.'), updated_at = UTC_TIMESTAMP()
WHERE id = 'generic-product-delivery' AND JSON_UNQUOTE(JSON_EXTRACT(payload, '$.Agents[1].instructions')) = '工作领域：产品方案、用户场景与验收规范。阅读已确认需求及现有代码，写出最小实现方案、接口影响、风险与验证计划到 design.md。';
UPDATE generic_templates
SET payload = JSON_SET(payload, '$.Agents[2].instructions', 'Domain: product proposals, user scenarios, and acceptance criteria. Independently review design.md against requirement.md for completeness, consistency, edge cases, and acceptance criteria. Write concrete issues, document locations, impact, and change suggestions to review.md. Blocking issues must clearly say REJECT; do not fabricate verification conclusions.'), updated_at = UTC_TIMESTAMP()
WHERE id = 'generic-product-delivery' AND JSON_UNQUOTE(JSON_EXTRACT(payload, '$.Agents[2].instructions')) = '工作领域：产品方案、用户场景与验收规范。独立审查改动及测试证据；按严重程度列出有位置与影响的缺陷及修复建议到 review.md。发现阻断问题必须明确写出 REJECT。不得伪造通过结论。';
UPDATE generic_templates
SET payload = JSON_SET(payload, '$.Agents[3].instructions', 'Domain: product proposals, user scenarios, and acceptance criteria. After human acceptance, reconcile requirement.md, design.md, and review.md; write what was completed, the acceptance outcome, open questions, known limits, and a deliverables list to delivery.md. Deliver workspace documents only—no Git token, commits, or PRs.'), updated_at = UTC_TIMESTAMP()
WHERE id = 'generic-product-delivery' AND JSON_UNQUOTE(JSON_EXTRACT(payload, '$.Agents[3].instructions')) = '工作领域：产品方案、用户场景与验收规范。核对各阶段证据与代码 diff，将实际完成内容、测试结果、已知限制及交付物清单写到 delivery.md。通过已配置的 GitHub MCP 创建 PR（仅当任务明确要求）；不得自行合并 PR。';
UPDATE generic_templates
SET payload = JSON_SET(payload, '$.Rules[0].id', 'public-product-documents'), updated_at = UTC_TIMESTAMP()
WHERE id = 'generic-product-delivery' AND JSON_UNQUOTE(JSON_EXTRACT(payload, '$.Rules[0].id')) = 'public-engineering';
UPDATE generic_templates
SET payload = JSON_SET(payload, '$.Rules[0].name', 'Product Documentation and Acceptance Constraints'), updated_at = UTC_TIMESTAMP()
WHERE id = 'generic-product-delivery' AND JSON_UNQUOTE(JSON_EXTRACT(payload, '$.Rules[0].name')) = '工程与验证约束';
UPDATE generic_templates
SET payload = JSON_SET(payload, '$.Agents[0].rules[0]', 'public-product-documents'), updated_at = UTC_TIMESTAMP()
WHERE id = 'generic-product-delivery' AND JSON_UNQUOTE(JSON_EXTRACT(payload, '$.Agents[0].rules[0]')) = 'public-engineering';
UPDATE generic_templates
SET payload = JSON_SET(payload, '$.Agents[1].rules[0]', 'public-product-documents'), updated_at = UTC_TIMESTAMP()
WHERE id = 'generic-product-delivery' AND JSON_UNQUOTE(JSON_EXTRACT(payload, '$.Agents[1].rules[0]')) = 'public-engineering';
UPDATE generic_templates
SET payload = JSON_SET(payload, '$.Agents[2].rules[0]', 'public-product-documents'), updated_at = UTC_TIMESTAMP()
WHERE id = 'generic-product-delivery' AND JSON_UNQUOTE(JSON_EXTRACT(payload, '$.Agents[2].rules[0]')) = 'public-engineering';
UPDATE generic_templates
SET payload = JSON_SET(payload, '$.Agents[3].rules[0]', 'public-product-documents'), updated_at = UTC_TIMESTAMP()
WHERE id = 'generic-product-delivery' AND JSON_UNQUOTE(JSON_EXTRACT(payload, '$.Agents[3].rules[0]')) = 'public-engineering';
UPDATE generic_templates
SET payload = JSON_SET(payload, '$.Rules[0].content', 'Complete the product proposal from user input and workspace documents; no code repository, Git token, or code build is required. State assumptions and open questions clearly; never fabricate facts, verification, or acceptance results, and never leak credentials. Write documents into the task workspace and archive them per node contract; when blocking issues appear, explain them and rework.'), updated_at = UTC_TIMESTAMP()
WHERE id = 'generic-product-delivery' AND JSON_UNQUOTE(JSON_EXTRACT(payload, '$.Rules[0].content')) = '先阅读仓库约束并明确范围；只修改任务所需文件。不得泄露凭据，不得伪造测试或交付证据。使用项目现有构建与测试命令，报告真实结果与限制。发布 PR 前检查 diff；未经任务授权不得合并主分支。';
COMMIT;
