#!/usr/bin/env node
// Reports production-source React Compiler coverage. File-level runtime output,
// recoverable function bailouts, components skipped without a diagnostic, and
// explicit opt-out directives are separate: a file can contain both memoized
// functions and functions the compiler skips.
import { readdirSync, readFileSync, statSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

import { transform } from "oxc-transform-react";
import ts from "typescript";

const compilerRuntime = "react/compiler-runtime";
const legacyReactCompilerMarker = "[ReactCompiler]";
const currentReactCompilerMarker = /react-compiler\(([^)\r\n]+)\):/i;
const scriptPath = fileURLToPath(import.meta.url);
const scriptDirectory = path.dirname(scriptPath);
const frontendRoot = path.resolve(scriptDirectory, "..");
const srcDir = path.join(frontendRoot, "src");

function collectSources(dir) {
  const files = [];
  for (const entry of readdirSync(dir)) {
    const full = path.join(dir, entry);
    if (statSync(full).isDirectory()) {
      files.push(...collectSources(full));
      continue;
    }
    if (!/\.tsx?$/.test(entry)) continue;
    // Test-only code never reaches the production build.
    if (entry.endsWith(".d.ts") || /\.(?:test|spec)\.tsx?$/.test(entry)) {
      continue;
    }
    files.push(full);
  }
  return files;
}

function sourceFileFor(filename, sourceText) {
  const scriptKind = filename.endsWith(".tsx")
    ? ts.ScriptKind.TSX
    : ts.ScriptKind.TS;
  return ts.createSourceFile(
    filename,
    sourceText,
    ts.ScriptTarget.Latest,
    true,
    scriptKind,
  );
}

function functionName(node, sourceFile) {
  if (ts.isConstructorDeclaration(node)) return "constructor";
  if (node.name) return node.name.getText(sourceFile);

  let parent = node.parent;
  while (
    parent &&
    (ts.isParenthesizedExpression(parent) ||
      ts.isAsExpression(parent) ||
      ts.isSatisfiesExpression(parent) ||
      ts.isCallExpression(parent))
  ) {
    parent = parent.parent;
  }

  if (
    parent &&
    (ts.isVariableDeclaration(parent) ||
      ts.isPropertyAssignment(parent) ||
      ts.isPropertyDeclaration(parent))
  ) {
    return parent.name.getText(sourceFile);
  }
  if (
    parent &&
    ts.isBinaryExpression(parent) &&
    parent.operatorToken.kind === ts.SyntaxKind.EqualsToken
  ) {
    return parent.left.getText(sourceFile);
  }
  return "<anonymous>";
}

function sourceLocation(sourceFile, position) {
  const { character, line } = sourceFile.getLineAndCharacterOfPosition(
    Math.max(0, Math.min(position, sourceFile.end)),
  );
  return { column: character + 1, line: line + 1 };
}

function collectFunctionBoundaries(sourceFile) {
  const boundaries = [];
  const visit = (node) => {
    if (ts.isFunctionLike(node) && node.body) {
      boundaries.push({
        end: node.end,
        name: functionName(node, sourceFile),
        node,
        start: node.getStart(sourceFile),
      });
    }
    ts.forEachChild(node, visit);
  };
  visit(sourceFile);
  return boundaries;
}

function containingFunction(boundaries, position) {
  let match;
  for (const boundary of boundaries) {
    if (boundary.start > position || boundary.end < position) continue;
    if (!match || boundary.end - boundary.start < match.end - match.start) {
      match = boundary;
    }
  }
  return match;
}

function directiveIn(statements, directive) {
  for (const statement of statements) {
    if (
      !ts.isExpressionStatement(statement) ||
      !ts.isStringLiteral(statement.expression)
    ) {
      return undefined;
    }
    if (statement.expression.text === directive) return statement;
  }
  return undefined;
}

function collectExplicitNoMemoBoundaries(sourceFile, boundaries) {
  return boundaries
    .map((boundary) => {
      const directive = explicitNoMemoDirective(boundary);
      if (!directive) return undefined;
      const { column, line } = sourceLocation(
        sourceFile,
        directive.getStart(sourceFile),
      );
      return { column, functionName: boundary.name, line };
    })
    .filter(Boolean)
    .sort(
      (left, right) =>
        left.line - right.line ||
        left.column - right.column ||
        left.functionName.localeCompare(right.functionName),
    );
}

function explicitNoMemoDirective(boundary) {
  if (!boundary || !ts.isBlock(boundary.node.body)) return undefined;
  return directiveIn(boundary.node.body.statements, "use no memo");
}

function isTransparentExpression(node) {
  return (
    ts.isParenthesizedExpression(node) ||
    ts.isAsExpression(node) ||
    ts.isSatisfiesExpression(node)
  );
}

function isUseCallbackCall(expression) {
  if (ts.isIdentifier(expression)) return expression.text === "useCallback";
  return (
    ts.isPropertyAccessExpression(expression) &&
    expression.name.text === "useCallback" &&
    ts.isIdentifier(expression.expression) &&
    expression.expression.text === "React"
  );
}

function isUseCallbackBoundary(boundary) {
  if (!boundary) return false;
  let node = boundary.node;
  let parent = node.parent;
  while (parent && isTransparentExpression(parent)) {
    node = parent;
    parent = parent.parent;
  }
  return (
    !!parent &&
    ts.isCallExpression(parent) &&
    parent.arguments[0] === node &&
    isUseCallbackCall(parent.expression)
  );
}

// Severity is not a bailout signal: current Todo bailouts arrive as "Advice".
function isRecoverableCompilerDiagnostic(diagnostic) {
  return [diagnostic.message, diagnostic.codeframe].some(
    (text) =>
      typeof text === "string" &&
      (text.includes(legacyReactCompilerMarker) ||
        currentReactCompilerMarker.test(text)),
  );
}

function currentCompilerDiagnosticCategory(diagnostic) {
  for (const text of [diagnostic.message, diagnostic.codeframe]) {
    if (typeof text !== "string") continue;
    const match = text.match(currentReactCompilerMarker);
    if (match) return match[1].trim();
  }
  return undefined;
}

function normalizedDiagnosticText(text, fallbackCategory) {
  let normalized = text.replace(/^\[ReactCompiler\]\s*/, "").trim();
  const currentMarker = normalized.match(/^react-compiler\(([^)\r\n]+)\):\s*/i);
  const category = currentMarker?.[1].trim() || fallbackCategory;
  if (currentMarker) normalized = normalized.slice(currentMarker[0].length);
  if (!category) return normalized;

  const categoryPrefix = `${category}:`;
  if (normalized.toLowerCase().startsWith(categoryPrefix.toLowerCase())) {
    return normalized;
  }
  return normalized ? `${categoryPrefix} ${normalized}` : category;
}

function diagnosticReason(diagnostic) {
  const category = currentCompilerDiagnosticCategory(diagnostic);
  const summary = normalizedDiagnosticText(diagnostic.message, category);
  const rawDetail = diagnostic.labels?.find((label) => label.message)?.message;
  const detail = rawDetail && normalizedDiagnosticText(rawDetail);
  return detail && !summary.includes(detail)
    ? `${summary} — ${detail}`
    : summary;
}

function collectRecoverableBailouts(sourceFile, boundaries, diagnostics) {
  const grouped = new Map();
  for (const diagnostic of diagnostics.filter(
    isRecoverableCompilerDiagnostic,
  )) {
    const label = diagnostic.labels?.find(
      ({ start }) => Number.isInteger(start) && start >= 0,
    );
    const position = label?.start ?? 0;
    const boundary = containingFunction(boundaries, position);
    const location = sourceLocation(sourceFile, position);
    const key = boundary
      ? `function:${boundary.start}:${boundary.end}`
      : `unscoped:${position}`;
    const existing = grouped.get(key) ?? {
      column: location.column,
      functionName: boundary?.name ?? "<module>",
      line: location.line,
      reasons: new Set(),
      boundary,
    };
    if (
      location.line < existing.line ||
      (location.line === existing.line && location.column < existing.column)
    ) {
      existing.line = location.line;
      existing.column = location.column;
    }
    existing.reasons.add(diagnosticReason(diagnostic));
    grouped.set(key, existing);
  }

  return [...grouped.values()]
    .map((bailout) => ({
      ...bailout,
      reasons: [...bailout.reasons].sort((left, right) =>
        left.localeCompare(right),
      ),
    }))
    .sort(
      (left, right) =>
        left.line - right.line ||
        left.column - right.column ||
        left.functionName.localeCompare(right.functionName),
    );
}

// Top-level function declarations and consts holding a function, also through
// a wrapping call such as memo() or forwardRef().
function topLevelFunctions(sourceFile) {
  const unwrap = (node) => {
    while (
      node &&
      (ts.isCallExpression(node) || isTransparentExpression(node))
    ) {
      node = ts.isCallExpression(node) ? node.arguments[0] : node.expression;
    }
    return node && (ts.isArrowFunction(node) || ts.isFunctionExpression(node))
      ? node
      : undefined;
  };
  const functions = [];
  for (const statement of sourceFile.statements) {
    if (
      ts.isFunctionDeclaration(statement) &&
      statement.name &&
      statement.body
    ) {
      functions.push({
        name: statement.name.text,
        nameNode: statement.name,
        node: statement,
      });
    } else if (ts.isVariableStatement(statement)) {
      for (const declaration of statement.declarationList.declarations) {
        const node =
          ts.isIdentifier(declaration.name) && unwrap(declaration.initializer);
        if (node) {
          functions.push({
            name: declaration.name.text,
            nameNode: declaration.name,
            node,
          });
        }
      }
    }
  }
  return functions;
}

function containsJsx(node) {
  if (
    ts.isJsxElement(node) ||
    ts.isJsxSelfClosingElement(node) ||
    ts.isJsxFragment(node)
  ) {
    return true;
  }
  return !!ts.forEachChild(node, containsJsx);
}

function isArrayExpression(expression) {
  while (expression && isTransparentExpression(expression)) {
    expression = expression.expression;
  }
  return (
    !!expression &&
    (ts.isArrayLiteralExpression(expression) ||
      (ts.isCallExpression(expression) &&
        ts.isPropertyAccessExpression(expression.expression) &&
        ["flatMap", "map"].includes(expression.expression.name.text)))
  );
}

function returnsArray(fn) {
  if (!ts.isBlock(fn.body)) return isArrayExpression(fn.body);
  const visit = (node) => {
    if (ts.isFunctionLike(node)) return false;
    if (ts.isReturnStatement(node)) return isArrayExpression(node.expression);
    return !!ts.forEachChild(node, visit);
  };
  return !!ts.forEachChild(fn.body, visit);
}

// Names of the top-level functions the compiler gave a memo cache: each opens
// with a call to the `c` it imports from the compiler runtime.
function memoizedFunctionNames(code) {
  const cache = code.match(
    /import\s*\{\s*c as (\w+)\s*\}\s*from\s*["']react\/compiler-runtime["']/,
  )?.[1];
  if (!cache) return new Set();
  const call = new RegExp(`\\b${cache}\\(`);
  const output = ts.createSourceFile(
    "output.js",
    code,
    ts.ScriptTarget.Latest,
    true,
    ts.ScriptKind.JS,
  );
  return new Set(
    topLevelFunctions(output)
      .filter(({ node }) => call.test(node.body.getText(output)))
      .map(({ name }) => name),
  );
}

// The compiler says nothing about a component it did not take for one: a
// bare array of JSX is the usual case. A component that bailed out with a
// diagnostic or says "use no memo" is reported elsewhere.
function collectUncompiledComponents(sourceFile, code, bailouts) {
  const memoized = memoizedFunctionNames(code);
  return topLevelFunctions(sourceFile)
    .filter(({ name, node }) => {
      if (!/^[A-Z]/.test(name) || memoized.has(name)) return false;
      if (!containsJsx(node) || explicitNoMemoDirective({ node })) return false;
      const start = node.getStart(sourceFile);
      return !bailouts.some(
        ({ boundary }) =>
          boundary && boundary.start >= start && boundary.end <= node.end,
      );
    })
    .map(({ name, nameNode, node }) => ({
      ...sourceLocation(sourceFile, nameNode.getStart(sourceFile)),
      functionName: name,
      reason: returnsArray(node)
        ? "returns an array; return a fragment"
        : "no memo cache in the compiled output",
    }));
}

function classifyTransformResult(result) {
  if (result.fatal || result.code.length === 0) return "fatal";
  return result.code.includes(compilerRuntime) ? "memoized" : "untouched";
}

export function analyzeCompilerCoverage(filename, sourceText, result) {
  const sourceFile = sourceFileFor(filename, sourceText);
  const boundaries = collectFunctionBoundaries(sourceFile);
  const status = classifyTransformResult(result);
  const recoverableBailouts =
    status === "fatal"
      ? []
      : collectRecoverableBailouts(sourceFile, boundaries, result.errors);
  const actionableBailouts = [];
  const manualMemoFallbacks = [];
  for (const bailout of recoverableBailouts) {
    if (explicitNoMemoDirective(bailout.boundary)) continue;
    if (isUseCallbackBoundary(bailout.boundary)) {
      manualMemoFallbacks.push(bailout);
    } else {
      actionableBailouts.push(bailout);
    }
  }

  const withoutInternalBoundary = (bailout) => {
    const { boundary: _boundary, ...publicBailout } = bailout;
    return publicBailout;
  };
  return {
    explicitNoMemoBoundaries: collectExplicitNoMemoBoundaries(
      sourceFile,
      boundaries,
    ),
    manualMemoFallbacks: manualMemoFallbacks.map(withoutInternalBoundary),
    recoverableBailouts: actionableBailouts.map(withoutInternalBoundary),
    status,
    uncompiledComponents:
      status === "fatal"
        ? []
        : collectUncompiledComponents(
            sourceFile,
            result.code,
            recoverableBailouts,
          ),
  };
}

function normalizedRelativePath(filename) {
  return filename.split(path.sep).join("/");
}

export function formatCompilerCoverageReport(
  results,
  { verbose = false } = {},
) {
  const ordered = [...results].sort((left, right) =>
    left.rel.localeCompare(right.rel),
  );
  const withStatus = (status) =>
    ordered.filter((result) => result.status === status);
  const fatal = withStatus("fatal");
  const actionable = ordered.flatMap((result) =>
    result.recoverableBailouts.map((bailout) => ({
      ...bailout,
      rel: result.rel,
    })),
  );
  const manual = ordered.flatMap((result) =>
    (result.manualMemoFallbacks ?? []).map((bailout) => ({
      ...bailout,
      rel: result.rel,
    })),
  );
  const uncompiled = ordered.flatMap((result) =>
    (result.uncompiledComponents ?? []).map((component) => ({
      ...component,
      rel: result.rel,
    })),
  );
  const explicit = ordered.flatMap((result) =>
    result.explicitNoMemoBoundaries.map((boundary) => ({
      ...boundary,
      rel: result.rel,
    })),
  );

  const lines = [
    "React Compiler coverage (production build, src without tests)",
    `  files emitting memoized code: ${withStatus("memoized").length}`,
    `  files with nothing to memoize: ${withStatus("untouched").length}`,
    `  fatal whole-file failures:     ${fatal.length}`,
  ];
  for (const { rel } of fatal) lines.push(`    - ${rel}`);

  lines.push(
    `  actionable recoverable function bailouts: ${actionable.length}`,
  );
  for (const bailout of actionable) {
    lines.push(
      `    - ${bailout.rel}:${bailout.line}:${bailout.column} ` +
        `${bailout.functionName} — ${bailout.reasons.join("; ")}`,
    );
  }

  lines.push(`  components skipped without a diagnostic: ${uncompiled.length}`);
  for (const component of uncompiled) {
    lines.push(
      `    - ${component.rel}:${component.line}:${component.column} ` +
        `${component.functionName} — ${component.reason}`,
    );
  }

  lines.push(`  manual memo fallback callbacks: ${manual.length}`);
  if (verbose) {
    for (const bailout of manual) {
      lines.push(
        `    - ${bailout.rel}:${bailout.line}:${bailout.column} ` +
          `${bailout.functionName} — ${bailout.reasons.join("; ")}`,
      );
    }
  }

  lines.push(`  explicit "use no memo" boundaries: ${explicit.length}`);
  if (verbose) {
    for (const boundary of explicit) {
      lines.push(
        `    - ${boundary.rel}:${boundary.line}:${boundary.column} ` +
          boundary.functionName,
      );
    }
  }
  if (!verbose && (manual.length > 0 || explicit.length > 0)) {
    lines.push(
      "  (rerun with COMPILER_COVERAGE_VERBOSE=1 to list accepted boundaries)",
    );
  }
  return lines.join("\n");
}

export function isVerboseCompilerCoverageRequested({
  argv = process.argv,
  env = process.env,
} = {}) {
  const verboseValues = new Set(["1", "true", "yes", "on"]);
  return (
    argv.includes("--verbose") ||
    verboseValues.has(
      String(env.COMPILER_COVERAGE_VERBOSE ?? "")
        .trim()
        .toLowerCase(),
    )
  );
}

async function main() {
  const files = collectSources(srcDir)
    .filter((file) => !file.startsWith(path.join(srcDir, "test") + path.sep))
    .sort((left, right) => left.localeCompare(right));
  const results = await Promise.all(
    files.map(async (file) => {
      const sourceText = readFileSync(file, "utf8");
      const transformResult = await transform(file, sourceText, {
        reactCompiler: {
          // Recoverable bailouts are only returned when asked for.
          reportDiagnostics: true,
          target: "19",
        },
        jsx: { runtime: "automatic" },
        sourcemap: false,
      });
      return {
        rel: normalizedRelativePath(path.relative(frontendRoot, file)),
        ...analyzeCompilerCoverage(file, sourceText, transformResult),
      };
    }),
  );
  console.log(
    formatCompilerCoverageReport(results, {
      verbose: isVerboseCompilerCoverageRequested(),
    }),
  );
}

if (process.argv[1] && path.resolve(process.argv[1]) === scriptPath) {
  await main();
}
