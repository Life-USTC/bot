//! Sandboxed typst `World` implementation.
//!
//! The world serves exactly one in-memory source file and a lazily-loaded,
//! process-global font set. It never touches the filesystem or the network
//! at compile time, keeping the sandbox semantics: requests cannot read
//! arbitrary files or fetch packages.

use std::path::PathBuf;
use std::sync::OnceLock;
use std::time::{SystemTime, UNIX_EPOCH};

use typst::diag::{FileError, FileResult};
use typst::foundations::{Bytes, Datetime, Dict};
use typst::syntax::{FileId, Source, VirtualPath};
use typst::text::{Font, FontBook};
use typst::utils::LazyHash;
use typst::{Library, World};

/// Process-global font set, loaded once from disk and shared (read-only)
/// across all requests. `Font` is internally reference counted, so cloning
/// a handle per request is cheap.
pub struct FontSet {
    book: LazyHash<FontBook>,
    fonts: Vec<Font>,
}

static FONTS: OnceLock<FontSet> = OnceLock::new();

/// Directories scanned for fonts. `RENDERD_FONT_DIR` (if set) is scanned
/// first; fonts from all existing directories are merged.
const FONT_DIR_CANDIDATES: &[&str] = &[
    "/usr/share/fonts/adobe-source-han-sans-cn-fonts",
    "/usr/share/fonts/google-noto-sans-cjk-fonts",
    "/usr/share/fonts/opentype/noto",
    "/usr/share/fonts/fira-code",
    "/usr/share/fonts/truetype/firacode",
];

// Debian and Ubuntu put emoji in the same directory as many unrelated
// typefaces. Load at most one named fallback, preferring the smaller face.
const EMOJI_FONT_FILES: &[&str] = &[
    "/usr/share/fonts/google-noto-emoji-fonts/NotoEmoji-Regular.ttf",
    "/usr/share/fonts/truetype/noto/NotoEmoji-Regular.ttf",
    "/usr/share/fonts/google-noto-color-emoji-fonts/Noto-COLRv1.ttf",
    "/usr/share/fonts/truetype/noto/NotoColorEmoji.ttf",
];

fn covers_emoji(font: &Font) -> bool {
    let coverage = &font.info().coverage;
    coverage.contains('📚' as u32) && coverage.contains('✨' as u32)
}

fn add_emoji_fallback(fonts: &mut Vec<Font>, files: &[&str]) {
    if fonts.iter().any(covers_emoji) {
        return;
    }
    for path in files {
        let Ok(data) = std::fs::read(path) else {
            continue;
        };
        if let Some(font) = Font::iter(Bytes::new(data)).find(covers_emoji) {
            tracing::info!(family = %font.info().family, "loaded emoji fallback");
            fonts.push(font);
            return;
        }
    }
}

/// Load (once) the global font set. Returns an error message if no usable
/// font was found.
pub fn fonts() -> Result<&'static FontSet, String> {
    // OnceLock::get_or_try_init is unstable; emulate it by caching a possible
    // error string alongside.
    static FONT_ERROR: OnceLock<Option<String>> = OnceLock::new();

    if let Some(set) = FONTS.get() {
        return Ok(set);
    }
    if let Some(Some(err)) = FONT_ERROR.get() {
        return Err(err.clone());
    }

    match load_fonts() {
        Ok(set) => {
            let _ = FONTS.set(set);
            Ok(FONTS.get().expect("font set just initialized"))
        }
        Err(err) => {
            let _ = FONT_ERROR.set(Some(err.clone()));
            Err(err)
        }
    }
}

fn load_fonts() -> Result<FontSet, String> {
    let mut dirs: Vec<PathBuf> = Vec::new();
    if let Ok(dir) = std::env::var("RENDERD_FONT_DIR") {
        if !dir.trim().is_empty() {
            dirs.push(PathBuf::from(dir));
        }
    }
    dirs.extend(FONT_DIR_CANDIDATES.iter().map(PathBuf::from));

    let mut fonts: Vec<Font> = Vec::new();
    let mut scanned = Vec::new();
    for dir in &dirs {
        scanned.push(dir.display().to_string());
        let entries = match std::fs::read_dir(dir) {
            Ok(entries) => entries,
            Err(_) => continue,
        };
        let mut count = 0usize;
        for entry in entries.flatten() {
            let path = entry.path();
            let is_font = path
                .extension()
                .and_then(|e| e.to_str())
                .map(|e| {
                    matches!(
                        e.to_ascii_lowercase().as_str(),
                        "otf" | "ttf" | "ttc" | "otc"
                    )
                })
                .unwrap_or(false);
            if !is_font {
                continue;
            }
            let data = match std::fs::read(&path) {
                Ok(data) => data,
                Err(_) => continue,
            };
            let before = fonts.len();
            fonts.extend(Font::iter(Bytes::new(data)));
            count += fonts.len() - before;
        }
        if count > 0 {
            tracing::info!(dir = %dir.display(), count, "loaded fonts");
        }
    }
    if fonts.is_empty() {
        return Err(format!("no fonts found in {}", scanned.join(", ")));
    }

    add_emoji_fallback(&mut fonts, EMOJI_FONT_FILES);
    // The deployment font directory provides CJK fonts, but no math face.
    fonts.extend(
        typst_assets::fonts()
            .flat_map(|data| Font::iter(Bytes::new(data)))
            .filter(|font| font.info().family == "New Computer Modern Math"),
    );
    let book = FontBook::from_fonts(fonts.iter());
    Ok(FontSet {
        book: LazyHash::new(book),
        fonts,
    })
}

/// One-off world for a single compile. Cheap to construct: the library is
/// static-ish and fonts are shared. All per-request state lives here, so
/// concurrent compiles never share mutable state.
pub struct SandboxWorld {
    library: LazyHash<Library>,
    main_id: FileId,
    main: Source,
}

impl SandboxWorld {
    pub fn new(source_text: String) -> Self {
        Self::with_inputs(source_text, Dict::new())
    }

    pub fn with_inputs(source_text: String, inputs: Dict) -> Self {
        let main_id = FileId::new(None, VirtualPath::new("main.typ"));
        let main = Source::new(main_id, source_text);
        Self {
            library: LazyHash::new(Library::builder().with_inputs(inputs).build()),
            main_id,
            main,
        }
    }
}

impl World for SandboxWorld {
    fn library(&self) -> &LazyHash<Library> {
        &self.library
    }

    fn book(&self) -> &LazyHash<FontBook> {
        // Failure here was already surfaced during startup warm-up; if a
        // request somehow races it, fall back to an empty book (compile will
        // report missing fonts rather than panic).
        match fonts() {
            Ok(set) => &set.book,
            Err(_) => {
                static EMPTY: OnceLock<LazyHash<FontBook>> = OnceLock::new();
                EMPTY.get_or_init(|| LazyHash::new(FontBook::new()))
            }
        }
    }

    fn main(&self) -> FileId {
        self.main_id
    }

    fn source(&self, id: FileId) -> FileResult<Source> {
        if id == self.main_id {
            Ok(self.main.clone())
        } else if let Some(text) = shared_template(id) {
            Ok(Source::new(id, text.to_string()))
        } else {
            Err(FileError::NotFound(id.vpath().as_rootless_path().into()))
        }
    }

    fn file(&self, id: FileId) -> FileResult<Bytes> {
        Err(FileError::NotFound(id.vpath().as_rootless_path().into()))
    }

    fn font(&self, index: usize) -> Option<Font> {
        fonts().ok()?.fonts.get(index).cloned()
    }

    fn today(&self, offset: Option<i64>) -> Option<Datetime> {
        let secs = SystemTime::now().duration_since(UNIX_EPOCH).ok()?.as_secs() as i64;
        let shifted = secs + offset.unwrap_or(0) * 3600;
        let days = shifted.div_euclid(86_400);
        let (year, month, day) = civil_from_days(days);
        Datetime::from_ymd(year, month, day)
    }
}

/// Shared fragments the card templates import: the design tokens and the
/// pieces built from them.
const STYLING_TYP: &str = include_str!("templates/styling.typ");
const UI_COMPONENT_TYP: &str = include_str!("templates/ui-component.typ");

fn shared_template(id: FileId) -> Option<&'static str> {
    match id.vpath().as_rootless_path().to_str()? {
        "styling.typ" => Some(STYLING_TYP),
        "ui-component.typ" => Some(UI_COMPONENT_TYP),
        _ => None,
    }
}

/// Howard Hinnant's civil-from-days algorithm.
fn civil_from_days(z: i64) -> (i32, u8, u8) {
    let z = z + 719_468;
    let era = z.div_euclid(146_097);
    let doe = z.rem_euclid(146_097);
    let yoe = (doe - doe / 1460 + doe / 36_524 - doe / 146_096) / 365;
    let y = yoe + era * 400;
    let doy = doe - (365 * yoe + yoe / 4 - yoe / 100);
    let mp = (5 * doy + 2) / 153;
    let d = doy - (153 * mp + 2) / 5 + 1;
    let m = if mp < 10 { mp + 3 } else { mp - 9 };
    let y = if m <= 2 { y + 1 } else { y };
    (y as i32, m as u8, d as u8)
}

#[cfg(test)]
mod font_tests {
    use super::*;

    #[test]
    fn missing_and_invalid_emoji_files_are_optional() {
        let mut faces = Vec::new();
        add_emoji_fallback(
            &mut faces,
            &[
                "missing.ttf",
                concat!(env!("CARGO_MANIFEST_DIR"), "/Cargo.toml"),
            ],
        );
        assert!(faces.is_empty());
    }

    #[test]
    fn installed_emoji_cover_task_titles_without_duplicating_faces() {
        let set = fonts().unwrap();
        if EMOJI_FONT_FILES
            .iter()
            .any(|p| std::path::Path::new(p).is_file())
        {
            assert!(set.fonts.iter().any(covers_emoji));
        }
        let mut faces = set.fonts.clone();
        add_emoji_fallback(&mut faces, EMOJI_FONT_FILES);
        assert_eq!(faces.len(), set.fonts.len());
    }
}

#[cfg(test)]
mod debug_compile_tests {
    /// Compile the typst file named by DEBUG_TYP_FILE and print diagnostics
    /// with line numbers. Used to debug generated template syntax quickly:
    /// `DEBUG_TYP_FILE=/tmp/gen.typ cargo test debug_compile -- --nocapture`.
    #[test]
    fn debug_compile() {
        let Ok(path) = std::env::var("DEBUG_TYP_FILE") else {
            return;
        };
        let source = std::fs::read_to_string(path).expect("read debug file");
        let world = super::SandboxWorld::new(source);
        let warned = typst::compile::<typst::layout::PagedDocument>(&world);
        use typst::World as _;
        let main = world.source(world.main()).unwrap();
        match warned.output {
            Ok(_) => println!("COMPILE OK"),
            Err(errors) => {
                for e in &errors {
                    let line = main
                        .range(e.span)
                        .and_then(|r| main.byte_to_line(r.start))
                        .map(|l| l + 1);
                    eprintln!("ERR line={:?}: {}", line, e.message);
                    for hint in &e.hints {
                        eprintln!("  hint: {hint}");
                    }
                }
                panic!("compile failed");
            }
        }
    }
}
