//! Composition primitives. Only validated math enters the math parser. Text
//! and table values are always literals, including strings that resemble code.
use crate::escape::typst_str;
use anyhow::{bail, ensure, Context};
use serde::Deserialize;
use typst::syntax::{parse_math, SyntaxKind, SyntaxNode};

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Card {
    blocks: Vec<Block>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Block {
    kind: String,
    #[serde(default)]
    text: String,
    #[serde(default)]
    header: Vec<String>,
    #[serde(default)]
    rows: Vec<Vec<String>>,
}

fn check_tree(node: &SyntaxNode, depth: usize) -> anyhow::Result<()> {
    ensure!(depth <= 24, "formula too deeply nested");
    match node.kind() {
        SyntaxKind::Hash
        | SyntaxKind::Code
        | SyntaxKind::LineComment
        | SyntaxKind::BlockComment
        | SyntaxKind::Raw => bail!("only math expressions are supported"),
        SyntaxKind::FuncCall => {
            let callee = node
                .children()
                .next()
                .context("missing math function")?
                .text()
                .as_str();
            ensure!(
                matches!(
                    callee,
                    "sqrt"
                        | "root"
                        | "frac"
                        | "binom"
                        | "mat"
                        | "vec"
                        | "cases"
                        | "abs"
                        | "norm"
                        | "floor"
                        | "ceil"
                        | "round"
                        | "lr"
                        | "mid"
                        | "bold"
                        | "upright"
                        | "cal"
                        | "bb"
                        | "op"
                        | "dot"
                        | "ddot"
                        | "hat"
                        | "tilde"
                        | "arrow"
                        | "overline"
                        | "underline"
                        | "overbrace"
                        | "underbrace"
                        | "cancel"
                        | "sin"
                        | "cos"
                        | "tan"
                        | "arcsin"
                        | "arccos"
                        | "arctan"
                        | "log"
                        | "ln"
                        | "exp"
                        | "lim"
                        | "det"
                        | "max"
                        | "min"
                        | "gcd"
                        | "Phi"
                        | "phi"
                        | "Gamma"
                        | "gamma"
                        | "Delta"
                        | "delta"
                        | "theta"
                        | "sigma"
                        | "mu"
                        | "lambda"
                        | "alpha"
                        | "beta"
                ),
                "unsupported math function {callee}"
            );
        }
        _ => {}
    }
    for child in node.children() {
        check_tree(child, depth + 1)?;
    }
    Ok(())
}

fn formula(index: usize, text: &str) -> anyhow::Result<String> {
    let text = text.trim();
    ensure!(
        !text.is_empty() && text.len() <= 480,
        "formula must contain 1 to 480 bytes"
    );
    ensure!(
        !text.contains(['#', '$', '\\', '\n', '\r', '`', '@'])
            && !text.contains("//")
            && !text.contains("/*"),
        "use Typst math only, without dollars, backslashes, comments or code"
    );
    ensure!(
        text.matches(['(', '[', '{', '^', '_', '/']).count() <= 48,
        "split complex expressions into smaller steps"
    );
    let tree = parse_math(text);
    if let Some(err) = tree.errors().first() {
        bail!("math syntax: {}", err.message);
    }
    check_tree(&tree, 0)?;
    Ok(format!("equation-block({index}, $ {text} $)"))
}

fn literal(value: &str, max: usize) -> anyhow::Result<String> {
    ensure!(
        value.chars().count() <= max
            && !value.chars().any(|ch| ch.is_control()
                || ch == '\u{fffd}'
                || ('\u{2580}'..='\u{259f}').contains(&ch)),
        "use a shorter single-line label without placeholder glyphs or control characters"
    );
    Ok(typst_str(value))
}

fn table(block: &Block) -> anyhow::Result<String> {
    let n = block.header.len();
    ensure!(
        (2..=4).contains(&n) && (1..=12).contains(&block.rows.len()),
        "use 2-4 columns and 1-12 rows"
    );
    let mut cells = Vec::new();
    for line in std::iter::once(&block.header).chain(&block.rows) {
        ensure!(line.len() == n, "row length must match header");
        for value in line {
            cells.push(literal(value, 40)?);
        }
    }
    Ok(format!("data-table({n}, ({}))", cells.join(",")))
}

fn diagram(b: &Block) -> anyhow::Result<String> {
    ensure!(
        b.header.is_empty() && (2..=8).contains(&b.rows.len()),
        "diagrams need 2-8 rows and no header"
    );
    let mut items = Vec::new();
    let mut max_value = 0.0_f64;
    for row in &b.rows {
        ensure!(
            row.len() == 2 && row.iter().all(|s| !s.trim().is_empty()),
            "each row needs two non-empty strings"
        );
        let label = literal(&row[0], 12)?;
        let detail = literal(&row[1], 36)?;
        if b.kind == "bars" {
            let value: f64 = row[1]
                .parse()
                .context("bars require decimal values without units")?;
            ensure!(
                row[1].len() <= 10
                    && row[1].bytes().all(|c| c.is_ascii_digit() || c == b'.')
                    && value.is_finite()
                    && value >= 0.0,
                "use short nonnegative numbers without units"
            );
            max_value = max_value.max(value);
            items.push(format!("({label},{detail},{value})"));
        } else {
            items.push(format!("({label},{detail})"));
        }
    }
    let rows = items.join(",");
    if b.kind == "bars" {
        ensure!(max_value > 0.0, "at least one bar must be positive");
        Ok(format!("bars(({rows}), {max_value})"))
    } else {
        Ok(format!("stages(({rows}), {})", b.kind == "timeline"))
    }
}

fn build(card: Card) -> anyhow::Result<String> {
    ensure!((1..=6).contains(&card.blocks.len()), "use 1-6 blocks");
    let mut body = String::new();
    let mut visual = false;
    let mut tables = 0;
    for (i, b) in card.blocks.iter().enumerate() {
        if i > 0 {
            body.push_str("v(12pt)\n");
        }
        if !matches!(b.kind.as_str(), "table" | "timeline" | "flow" | "bars") {
            ensure!(
                b.header.is_empty() && b.rows.is_empty() && !b.text.trim().is_empty(),
                "non-table blocks need text only"
            );
        }
        let item = match b.kind.as_str() {
            "formula" => {
                visual = true;
                formula(i + 1, &b.text).with_context(|| format!("formula block {}", i + 1))?
            }
            "table" => {
                visual = true;
                tables += 1;
                ensure!(
                    tables <= 2 && b.text.is_empty(),
                    "use up to two tables with header and rows only"
                );
                table(b)?
            }
            "flow" | "timeline" | "bars" => {
                visual = true;
                let chart = diagram(b)?;
                if b.text.is_empty() {
                    chart
                } else {
                    format!("heading-block({})\nv(12pt)\n{chart}", literal(&b.text, 28)?)
                }
            }
            "heading" => format!("heading-block({})", literal(&b.text, 28)?),
            "metric" => {
                visual = true;
                format!("metric-block({})", literal(&b.text, 28)?)
            }
            "note" => format!("note-block({})", literal(&b.text, 90)?),
            _ => bail!("unknown block kind"),
        };
        body.push_str(&item);
        body.push('\n');
    }
    ensure!(visual, "send ordinary prose as QQ text");
    Ok(include_str!("../templates/composition.typ").replace("__BLOCKS__", &body))
}

pub fn render(payload: &serde_json::Value, scale: f32) -> anyhow::Result<(Vec<u8>, u32, u32)> {
    ensure!(payload.to_string().len() <= 12_288, "composition too large");
    let card: Card = serde_json::from_value(payload.clone())?;
    let source = build(card).map_err(|e| anyhow::anyhow!("{e:#}"))?;
    super::compile_png(source, scale)
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;
    #[test]
    fn formula_and_literal_table_share_opaque_paper() {
        let data = json!({"blocks":[{"kind":"heading","text":"例题"},{"kind":"metric","text":"2 项"},{"kind":"formula","text":"x = (-b plus.minus sqrt(b^2 - 4 a c))/(2 a)"},{"kind":"table","header":["符号","含义"],"rows":[["$5 | C#","#panic(1)"]]},{"kind":"note","text":"检查条件"}]});
        let (png, _, _) = render(&data, 2.0).unwrap();
        let im = tiny_skia::Pixmap::decode_png(&png).unwrap();
        assert!(im.pixels().iter().all(|p| p.alpha() == 255));
        assert_eq!(&im.data()[..4], &[255; 4]);
    }
    #[test]
    fn diagrams_validate_and_escape_rows() {
        for kind in ["timeline", "flow", "bars"] {
            let rows = json!([["#panic(1)", "0"], ["$x$", "12.5"]]);
            render(&json!({"blocks":[{"kind":kind,"rows":rows}]}), 2.0).unwrap();
            assert!(render(&json!({"blocks":[{"kind":kind,"rows":[["a"],["b"]]}]}), 1.0).is_err());
        }
        for value in ["-1", "NaN", "inf", "0", "9pt", "#panic(1)"] {
            assert!(render(
                &json!({"blocks":[{"kind":"bars","rows":[["x","0"],["y",value]]}]}),
                1.0
            )
            .is_err());
        }
    }
    #[test]
    fn invalid_math_never_becomes_markup() {
        for s in [
            "$ #read(\"x\") $",
            "x #eval(1)",
            "x // comment",
            "x /* comment */",
            r"\frac{1}{2}",
            "x\ny",
            "sqrt(",
            "eval(\"1\")",
            "x $]",
        ] {
            assert!(formula(1, s).is_err(), "{s}");
        }
        for s in [
            "mat(a,b;c,d)",
            "P(A | B)",
            "Phi(x)",
            "cases(x & x >= 0, -x & x < 0)",
            "sum_(i=1)^n i = frac(n(n+1),2)",
        ] {
            render(&json!({"blocks":[{"kind":"formula","text":s}]}), 1.0).unwrap();
        }
    }
    #[test]
    fn rejects_malformed_and_oversized_cards() {
        for data in [
            json!({"blocks":[]}),
            json!({"blocks":[{"kind":"note","text":"hello"}]}),
            json!({"blocks":[{"kind":"table","header":["a","b"],"rows":[["a"]]}]}),
            json!({"blocks":[{"kind":"formula","text":"2S_n = (a_1 + a_n) + (a_2 + a_(n-1)) + dots.c + (a_n + a_1)"}]}),
            json!({"blocks":[{"kind":"formula","text":"x + ".repeat(30)+"x"}]}),
        ] {
            assert!(render(&data, 1.0).is_err());
        }
    }
}
