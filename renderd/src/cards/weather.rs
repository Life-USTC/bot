//! Weather card rendering: validated JSON payload -> Typst source -> PNG.
//!
//! Weather semantics stay in the Go response layer. This module validates the
//! structured values, computes chart coordinates, and hands the
//! remaining layout to the Typst weather template.
//! Strings are escaped before they become source code; the sidecar never gives
//! Typst filesystem or network access.

use anyhow::{bail, Context};
use serde::Deserialize;

use super::{MAX_LABEL_BYTES, MAX_TEXT_BYTES};
use crate::escape::typst_str;

// Keep these values in step with weather.typ. They are renderer constants for
// chart coordinates, not caller-controlled page geometry.
const CONTENT_WIDTH: f64 = 277.0;
const CHART_PLOT_LEFT: f64 = 0.0;
const CHART_PLOT_RIGHT: f64 = CONTENT_WIDTH;
const CHART_PLOT_BOTTOM: f64 = 112.0;
const CHART_TEMP_RANGE: f64 = 72.0;
const CHART_MAX_BAR_HEIGHT: f64 = 30.0;

const MAX_LOCATIONS: usize = 16;
const MAX_HOURLY_POINTS: usize = 168;
const MAX_DAILY_POINTS: usize = 31;
const MAX_ALERTS: usize = 32;
const MAX_NUMERIC_VALUE: f64 = 1_000_000.0;

#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct WeatherPayload {
    #[serde(default)]
    pub title: String,
    #[serde(default)]
    pub meta: String,
    #[serde(default)]
    pub notice: String,
    #[serde(default)]
    pub footer: Vec<String>,
    #[serde(default)]
    pub locations: Vec<WeatherLocation>,
}

#[derive(Debug, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct WeatherLocation {
    pub name: String,
    #[serde(default)]
    pub meta: String,
    #[serde(default)]
    pub hourly_note: String,
    #[serde(default)]
    pub current: WeatherCurrent,
    #[serde(default)]
    pub hourly: Vec<WeatherHour>,
    #[serde(default)]
    pub daily: Vec<WeatherDay>,
    #[serde(default)]
    pub alerts: Vec<String>,
}

#[derive(Debug, Default, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct WeatherCurrent {
    #[serde(default)]
    pub temperature: Option<f64>,
    #[serde(default)]
    pub observation_text: String,
    #[serde(default)]
    pub feels_like_text: String,
    #[serde(default)]
    pub condition_text: String,
    #[serde(default)]
    pub icon: String,
    #[serde(default)]
    pub high: f64,
    #[serde(default)]
    pub low: f64,
    #[serde(default)]
    pub has_range: bool,
    #[serde(default)]
    pub humidity_text: String,
    #[serde(default)]
    pub wind_text: String,
}

#[derive(Debug, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct WeatherHour {
    #[serde(default)]
    pub label: String,
    #[serde(default)]
    pub temperature: f64,
    #[serde(default)]
    pub precipitation_probability: Option<f64>,
    #[serde(default)]
    pub offset: Option<usize>,
}

#[derive(Debug, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct WeatherDay {
    #[serde(default)]
    pub label: String,
    #[serde(default)]
    pub low: f64,
    #[serde(default)]
    pub high: f64,
    #[serde(default)]
    pub condition_text: String,
    #[serde(default)]
    pub icon: String,
}

impl WeatherPayload {
    fn validate(&self) -> anyhow::Result<()> {
        let mut total = 0;
        if self.title.trim().is_empty() {
            bail!("weather payload title is empty");
        }
        check_text(&mut total, "title", &self.title, MAX_TEXT_BYTES)?;
        check_text(&mut total, "meta", &self.meta, MAX_TEXT_BYTES)?;
        check_text(&mut total, "notice", &self.notice, MAX_TEXT_BYTES)?;
        if self.footer.len() > 2 {
            bail!(
                "weather payload footer has {} lines; at most 2 are supported",
                self.footer.len()
            );
        }
        for (index, line) in self.footer.iter().enumerate() {
            check_text(
                &mut total,
                &format!("footer[{index}]"),
                line,
                MAX_TEXT_BYTES,
            )?;
        }
        if self.locations.is_empty() {
            bail!("weather render requires at least one location");
        }
        if self.locations.len() > MAX_LOCATIONS {
            bail!(
                "weather payload has too many locations ({} > {MAX_LOCATIONS})",
                self.locations.len()
            );
        }
        for (index, location) in self.locations.iter().enumerate() {
            location.validate(index, &mut total)?;
        }
        Ok(())
    }
}

impl WeatherLocation {
    fn validate(&self, index: usize, total: &mut usize) -> anyhow::Result<()> {
        check_text(
            total,
            &format!("locations[{index}].name"),
            &self.name,
            MAX_LABEL_BYTES,
        )?;
        if self.name.trim().is_empty() {
            bail!("locations[{index}].name is empty");
        }
        check_text(
            total,
            &format!("locations[{index}].meta"),
            &self.meta,
            MAX_TEXT_BYTES,
        )?;
        check_text(
            total,
            &format!("locations[{index}].hourly_note"),
            &self.hourly_note,
            MAX_TEXT_BYTES,
        )?;
        self.current.validate(index, total)?;
        if self.hourly.len() > MAX_HOURLY_POINTS {
            bail!(
                "locations[{index}].hourly has too many points ({} > {MAX_HOURLY_POINTS})",
                self.hourly.len()
            );
        }
        for (point, hour) in self.hourly.iter().enumerate() {
            check_text(
                total,
                &format!("locations[{index}].hourly[{point}].label"),
                &hour.label,
                MAX_LABEL_BYTES,
            )?;
            finite(
                &format!("locations[{index}].hourly[{point}].temperature"),
                hour.temperature,
            )?;
            if let Some(probability) = hour.precipitation_probability {
                if !(0.0..=100.0).contains(&probability) {
                    bail!("locations[{index}].hourly[{point}].precipitation_probability must be 0..=100");
                }
            }
            // Stored cards written before offsets used consecutive indexes.
            let slot = hour.offset.unwrap_or(point);
            if slot >= MAX_HOURLY_POINTS
                || (point == 0 && slot != 0)
                || (point > 0 && slot <= self.hourly[point - 1].offset.unwrap_or(point - 1))
            {
                bail!("locations[{index}].hourly[{point}].offset must increase from zero within the forecast window");
            }
        }
        if self.daily.len() > MAX_DAILY_POINTS {
            bail!(
                "locations[{index}].daily has too many points ({} > {MAX_DAILY_POINTS})",
                self.daily.len()
            );
        }
        for (point, day) in self.daily.iter().enumerate() {
            for (field, text) in [
                ("icon", &day.icon),
                ("label", &day.label),
                ("condition_text", &day.condition_text),
            ] {
                check_text(
                    total,
                    &format!("locations[{index}].daily[{point}].{field}"),
                    text,
                    MAX_LABEL_BYTES,
                )?;
            }
            finite(&format!("locations[{index}].daily[{point}].low"), day.low)?;
            finite(&format!("locations[{index}].daily[{point}].high"), day.high)?;
            if day.high < day.low {
                bail!("locations[{index}].daily[{point}].high must be >= low");
            }
        }
        if self.alerts.len() > MAX_ALERTS {
            bail!(
                "locations[{index}].alerts has too many entries ({} > {MAX_ALERTS})",
                self.alerts.len()
            );
        }
        for (alert, text) in self.alerts.iter().enumerate() {
            check_text(
                total,
                &format!("locations[{index}].alerts[{alert}]"),
                text,
                MAX_TEXT_BYTES,
            )?;
        }
        Ok(())
    }
}

impl WeatherCurrent {
    fn validate(&self, index: usize, total: &mut usize) -> anyhow::Result<()> {
        let prefix = format!("locations[{index}].current");
        if let Some(temperature) = self.temperature {
            finite(&format!("{prefix}.temperature"), temperature)?;
        }
        finite(&format!("{prefix}.high"), self.high)?;
        finite(&format!("{prefix}.low"), self.low)?;
        for (field, text) in [
            ("observation_text", &self.observation_text),
            ("feels_like_text", &self.feels_like_text),
            ("condition_text", &self.condition_text),
            ("icon", &self.icon),
            ("humidity_text", &self.humidity_text),
            ("wind_text", &self.wind_text),
        ] {
            check_text(total, &format!("{prefix}.{field}"), text, MAX_LABEL_BYTES)?;
        }
        if self.has_range && self.high < self.low {
            bail!("{prefix}.high must be >= low");
        }
        Ok(())
    }
}

// Account for each field once, with the same limits for saved and new cards.
fn check_text(total: &mut usize, field: &str, value: &str, limit: usize) -> anyhow::Result<()> {
    super::check_text(field, value, limit)?;
    super::check_text_budget(total, field, value)
}

fn finite(field: &str, value: f64) -> anyhow::Result<()> {
    if !value.is_finite() || value.abs() > MAX_NUMERIC_VALUE {
        bail!("{field} must be finite and within +/-{MAX_NUMERIC_VALUE}");
    }
    Ok(())
}

/// Render a validated weather payload. Returns `(png_bytes, width_px,
/// height_px)` just like the other card renderers. The Typst page owns its
/// height, so there is no caller-supplied geometry to trust or preserve.
pub fn render(payload: &serde_json::Value, scale: f32) -> anyhow::Result<(Vec<u8>, u32, u32)> {
    let req: WeatherPayload =
        serde_json::from_value(payload.clone()).context("invalid weather payload")?;
    req.validate()?;
    let source = build_source(&req);
    super::compile_png(source, scale)
}

fn build_source(req: &WeatherPayload) -> String {
    TEMPLATE.replace("__DATA__", &data_literal(req))
}

fn data_literal(req: &WeatherPayload) -> String {
    let mut out = String::new();
    out.push('(');
    out.push_str(&format!("title: {}, ", typst_str(&req.title)));
    out.push_str(&format!("meta: {}, ", typst_str(&req.meta)));
    out.push_str(&format!("notice: {}, ", typst_str(&req.notice)));
    out.push_str("footer: (");
    for line in &req.footer {
        out.push_str(&typst_str(line));
        out.push_str(", ");
    }
    out.push_str("), locations: (");
    for location in &req.locations {
        location_literal(&mut out, location);
        out.push_str(", ");
    }
    out.push_str("))");
    out
}

fn location_literal(out: &mut String, location: &WeatherLocation) {
    let current = &location.current;
    let plot = hourly_plot(&location.hourly);
    // Queued cards may include the old wording in preformatted labels.
    let observation = match current.observation_text.as_str() {
        "模型估算" => "",
        label => label,
    };
    let mut note = location.hourly_note.replace("降水概率最高", "降水概率峰值");
    if location.hourly.len() == 1 && note.is_empty() {
        let hour = &location.hourly[0];
        note = format!("{} {}", hour.label, format_temp(hour.temperature));
        if let Some(probability) = hour.precipitation_probability {
            note.push_str(&format!(" 降水概率 {probability}%"));
        }
    } else if let Some(i) = plot.peak.filter(|_| note.is_empty()) {
        let hour = &location.hourly[i];
        if let Some(probability) = hour.precipitation_probability {
            note = format!("{} 降水概率峰值 {}%", hour.label, probability);
        }
    }
    out.push_str("(name: ");
    out.push_str(&typst_str(&location.name));
    out.push_str(&format!(
        ", meta: {}, hourly_note: {}, current: (",
        typst_str(&location.meta),
        typst_str(&note)
    ));
    out.push_str(&format!(
        "observation_text: {}, feels_like_text: {}, temperature_text: {}, condition_text: {}, icon: {}, \
         high_text: {}, low_text: {}, has_range: {}, humidity_text: {}, wind_text: {}), ",
        typst_str(observation),
        typst_str(&current.feels_like_text),
        typst_str(&current.temperature.map(format_temp).unwrap_or_default()),
        typst_str(&current.condition_text),
        typst_str(&current.icon),
        typst_str(&format_temp(current.high)),
        typst_str(&format_temp(current.low)),
        current.has_range,
        typst_str(&current.humidity_text),
        typst_str(&current.wind_text),
    ));

    out.push_str("hourly: (");
    for (index, hour) in location.hourly.iter().enumerate() {
        let point = &plot.points[index];
        out.push_str(&format!(
            "(label: {}, temperature_text: {}, bar_height: {}, bar_width: {}, \
             x: {}, y: {}, tick: {}, low: {}, high: {}, peak: {}, isolated: {}, \
             has_probability: {}), ",
            typst_str(&hour.label),
            typst_str(&format_temp(hour.temperature)),
            super::fmt_num(point.bar_height),
            super::fmt_num(point.bar_width),
            super::fmt_num(point.x),
            super::fmt_num(point.y),
            point.tick,
            index == plot.low
                && format_temp(hour.temperature)
                    != format_temp(location.hourly[plot.high].temperature),
            index == plot.high,
            plot.peak == Some(index),
            point.isolated,
            hour.precipitation_probability.is_some(),
        ));
    }
    out.push_str("), curves: (");
    for curve in &plot.curves {
        out.push('(');
        for (x, y) in curve {
            out.push_str(&format!(
                "({}, {}), ",
                super::fmt_num(*x),
                super::fmt_num(*y)
            ));
        }
        out.push_str("), ");
    }
    out.push_str("), daily: (");
    let daily_bars = daily_bar_geometry(&location.daily);
    for (index, day) in location.daily.iter().enumerate() {
        let (fill_left, fill_width) = daily_bars[index];
        out.push_str(&format!(
            "(label: {}, low: {}, high: {}, low_text: {}, high_text: {}, \
             condition_text: {}, icon: {}, fill_left: {}, fill_width: {}), ",
            typst_str(&day.label),
            super::fmt_num(day.low),
            super::fmt_num(day.high),
            typst_str(&format_temp(day.low)),
            typst_str(&format_temp(day.high)),
            typst_str(&day.condition_text),
            typst_str(&day.icon),
            super::fmt_num(fill_left),
            super::fmt_num(fill_width),
        ));
    }
    out.push_str("), alerts: (");
    for alert in &location.alerts {
        out.push_str(&typst_str(alert));
        out.push_str(", ");
    }
    out.push_str("))");
}

fn format_temp(value: f64) -> String {
    // Match the weather page and the Go summary, including negative ties.
    format!("{}°", (value + 0.5).floor() as i64)
}

#[derive(Debug)]
struct PlotPoint {
    x: f64,
    y: f64,
    bar_height: f64,
    bar_width: f64,
    tick: bool,
    isolated: bool,
}

#[derive(Debug, Default)]
struct HourlyPlot {
    points: Vec<PlotPoint>,
    // Each uninterrupted run has its own curve and fill.
    curves: Vec<Vec<(f64, f64)>>,
    low: usize,
    high: usize,
    peak: Option<usize>,
}

fn hourly_plot(hours: &[WeatherHour]) -> HourlyPlot {
    let mut plot = HourlyPlot::default();
    if hours.is_empty() {
        return plot;
    }
    let slot = |i: usize| hours[i].offset.unwrap_or(i);
    let width = (CHART_PLOT_RIGHT - CHART_PLOT_LEFT) / (slot(hours.len() - 1) + 1) as f64;
    let mut peak = 0.0;
    for (i, hour) in hours.iter().enumerate() {
        if hour.temperature < hours[plot.low].temperature {
            plot.low = i;
        }
        if hour.temperature > hours[plot.high].temperature {
            plot.high = i;
        }
        if let Some(probability) = hour.precipitation_probability {
            if probability > peak {
                plot.peak = Some(i);
                peak = probability;
            }
        }
    }
    let low = hours[plot.low].temperature;
    let high = hours[plot.high].temperature;
    let center = (low + high) / 2.0;
    let temp_y = |value: f64| {
        CHART_PLOT_BOTTOM / 2.0 - (value - center) / (high - low).max(2.0) * CHART_TEMP_RANGE
    };
    for (index, hour) in hours.iter().enumerate() {
        let probability = hour.precipitation_probability.unwrap_or(0.0);
        let bar_height = if probability > 0.0 {
            (probability / 100.0 * CHART_MAX_BAR_HEIGHT).max(2.0)
        } else {
            0.0
        };
        plot.points.push(PlotPoint {
            x: CHART_PLOT_LEFT + width * (slot(index) as f64 + 0.5),
            y: temp_y(hour.temperature),
            bar_height,
            bar_width: (width * 0.44).min(12.0),
            tick: false,
            isolated: false,
        });
    }

    // Keep both ends, then pick evenly spaced clock labels with room for HH:mm.
    let last = hours.len() - 1;
    plot.points[0].tick = true;
    plot.points[last].tick = true;
    let mut previous = 0;
    for step in 1..4 {
        let target = (slot(last) * step + 2) / 4;
        if let Some(i) = (1..last).min_by_key(|&i| slot(i).abs_diff(target)) {
            if plot.points[i].x - plot.points[previous].x >= 46.0
                && plot.points[last].x - plot.points[i].x >= 46.0
            {
                plot.points[i].tick = true;
                previous = i;
            }
        }
    }

    let mut start = 0;
    for end in 1..=hours.len() {
        if end < hours.len() && slot(end) == slot(end - 1) + 1 {
            continue;
        }
        if end == start + 1 {
            plot.points[start].isolated = true;
        } else {
            let temperatures: Vec<_> = hours[start..end].iter().map(|h| h.temperature).collect();
            let samples = 12;
            let x0 = plot.points[start].x;
            let curve = catmull_rom(&temperatures, samples)
                .into_iter()
                .enumerate()
                .map(|(i, t)| (x0 + width * i as f64 / samples as f64, temp_y(t)))
                .collect();
            plot.curves.push(curve);
        }
        start = end;
    }
    plot
}

/// Express the temperature range as fractions of the track. The template
/// owns its width, including the room reserved for the condition and icon.
fn daily_bar_geometry(days: &[WeatherDay]) -> Vec<(f64, f64)> {
    if days.is_empty() {
        return Vec::new();
    }
    let low = days.iter().map(|d| d.low).fold(f64::INFINITY, f64::min);
    let high = days
        .iter()
        .map(|d| d.high)
        .fold(f64::NEG_INFINITY, f64::max);
    let span = high - low;
    days.iter()
        .map(|day| {
            if span == 0.0 {
                (0.5, 0.0)
            } else {
                ((day.low - low) / span, (day.high - day.low) / span)
            }
        })
        .collect()
}

fn catmull_rom(values: &[f64], samples: usize) -> Vec<f64> {
    if values.len() < 2 || samples == 0 {
        return values.to_vec();
    }
    let at = |index: isize| -> f64 {
        if index < 0 {
            values[0]
        } else if index as usize >= values.len() {
            values[values.len() - 1]
        } else {
            values[index as usize]
        }
    };
    let mut output = Vec::with_capacity((values.len() - 1) * samples + 1);
    for segment in 0..values.len() - 1 {
        let p0 = at(segment as isize - 1);
        let p1 = at(segment as isize);
        let p2 = at(segment as isize + 1);
        let p3 = at(segment as isize + 2);
        for step in 0..samples {
            let t = step as f64 / samples as f64;
            let t2 = t * t;
            let t3 = t2 * t;
            let value = 0.5
                * ((2.0 * p1)
                    + (-p0 + p2) * t
                    + (2.0 * p0 - 5.0 * p1 + 4.0 * p2 - p3) * t2
                    + (-p0 + 3.0 * p1 - 3.0 * p2 + p3) * t3);
            output.push(value.clamp(p1.min(p2), p1.max(p2)));
        }
    }
    output.push(*values.last().unwrap());
    output
}

const TEMPLATE: &str = include_str!("../templates/weather.typ");

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    const SINGLE_WIDTH: u32 = 325;
    const DOUBLE_WIDTH: u32 = 630;

    fn valid_payload() -> serde_json::Value {
        json!({
            "title": "天气",
            "meta": "更新于 15:04 · 数据来源：和风天气",
            "footer": ["15:04 · 工作日", "Life @ USTC"],
            "locations": [{
                "name": "本部",
                "current": {
                    "temperature": 24.4,
                    "conditionText": "阴",
                    "icon": "cloudy",
                    "high": 27,
                    "low": 20,
                    "hasRange": true,
                    "humidityText": "78%",
                    "windText": "东北风 3 级"
                },
                "hourly": [
                    {"label": "16:00", "temperature": 25, "precipitationProbability": 60},
                    {"label": "17:00", "temperature": 25.5, "precipitationProbability": 60},
                    {"label": "18:00", "temperature": 24, "precipitationProbability": 30},
                    {"label": "19:00", "temperature": 23, "precipitationProbability": 0}
                ],
                "daily": [{"label": "今天", "low": 20, "high": 27, "conditionText": "阴"}],
                "alerts": ["高温黄色预警"]
            }]
        })
    }

    #[test]
    fn validates_weather_payload_without_caller_geometry() {
        let req: WeatherPayload = serde_json::from_value(valid_payload()).unwrap();
        req.validate().unwrap();
        let source = build_source(&req);
        assert!(source.contains(&format!("content-width = {CONTENT_WIDTH}pt")));
        assert!(!source.contains("canvas_width:"));
    }

    #[test]
    fn rejects_legacy_geometry_fields() {
        let mut value = valid_payload();
        value["canvas_width"] = json!(920);
        let error = serde_json::from_value::<WeatherPayload>(value)
            .unwrap_err()
            .to_string();
        assert!(error.contains("unknown field"), "unexpected error: {error}");
    }

    #[test]
    fn rejects_bad_probability_and_empty_locations() {
        let mut value = valid_payload();
        value["locations"][0]["hourly"][0]["precipitationProbability"] = json!(101);
        let req: WeatherPayload = serde_json::from_value(value).unwrap();
        assert!(req.validate().unwrap_err().to_string().contains("0..=100"));

        let mut value = valid_payload();
        value["locations"] = json!([]);
        let req: WeatherPayload = serde_json::from_value(value).unwrap();
        assert!(req
            .validate()
            .unwrap_err()
            .to_string()
            .contains("at least one location"));

        let mut value = valid_payload();
        value["locations"][0]["daily"][0]["high"] = json!(19);
        let req: WeatherPayload = serde_json::from_value(value).unwrap();
        assert!(req
            .validate()
            .unwrap_err()
            .to_string()
            .contains("daily[0].high must be >= low"));
    }

    #[test]
    fn labels_match_the_page_at_half_degrees_and_zero() {
        for (t, label) in [
            (-4.51, "-5°"),
            (-4.5, "-4°"),
            (-3.5, "-3°"),
            (-0.5, "0°"),
            (-0.01, "0°"),
            (0.0, "0°"),
            (2.5, "3°"),
        ] {
            assert_eq!(format_temp(t), label);
        }
        let mut payload = valid_payload();
        payload["locations"][0]["current"]["temperature"] = json!(null);
        payload["locations"][0]["daily"][0]["low"] = json!(-4.5);
        payload["locations"][0]["daily"][0]["icon"] = json!("cloud-rain");
        payload["locations"][0]["alerts"] = json!(["模拟提醒（蓝色）\n预警正文"]);
        payload["notice"] = json!("高新校区暂时查不到天气");
        let req: WeatherPayload = serde_json::from_value(payload.clone()).unwrap();
        req.validate().unwrap();
        let data = data_literal(&req);
        for field in [
            "temperature_text: \"\"",
            "low_text: \"-4°\"",
            "icon: \"cloud-rain\"",
            "预警正文",
            "高新校区暂时查不到天气",
        ] {
            assert!(data.contains(field), "missing {field}");
        }
        let (missing, width, _) = render(&payload, 1.0).unwrap();
        assert_eq!(width, SINGLE_WIDTH);
        payload["locations"][0]["current"]["temperature"] = json!(0);
        let (zero, _, _) = render(&payload, 1.0).unwrap();
        assert_ne!(missing, zero);
    }

    #[test]
    fn updates_saved_weather_labels_and_preserves_observations() {
        let mut req: WeatherPayload = serde_json::from_value(valid_payload()).unwrap();
        req.locations[0].current.observation_text = "模型估算".into();
        req.locations[0].hourly_note = "17:00 降水概率最高 95%".into();
        let data = data_literal(&req);
        assert!(!data.contains("模型估算"));
        assert!(data.contains("17:00 降水概率峰值 95%"));
        req.locations[0].current.observation_text = "实测 16:05".into();
        assert!(data_literal(&req).contains("实测 16:05"));
    }

    #[test]
    fn marks_peaks_between_ticks_and_keeps_missing_hours_empty() {
        let hours: Vec<WeatherHour> = serde_json::from_value(json!([
            {"label":"23:00","temperature":1.2,"precipitationProbability":30},
            {"label":"00:00","temperature":-4.5,"precipitationProbability":95},
            {"label":"02:00","temperature":0,"offset":3,"precipitationProbability":null},
            {"label":"03:00","temperature":3,"offset":4,"precipitationProbability":30},
            {"label":"05:00","temperature":2,"offset":6,"precipitationProbability":0}
        ]))
        .unwrap();
        let plot = hourly_plot(&hours);
        assert_eq!(plot.low, 1);
        assert_eq!(plot.high, 3);
        assert_eq!(plot.peak, Some(1));
        assert_eq!(plot.curves.len(), 2);
        assert_eq!(plot.curves[0].last().unwrap().0, plot.points[1].x);
        assert_eq!(plot.curves[1].first().unwrap().0, plot.points[2].x);
        assert!(plot.points[4].isolated);
        assert!((plot.points[2].x - plot.points[1].x - 2.0 * CONTENT_WIDTH / 7.0).abs() < 1e-6);
        let mut legacy = valid_payload();
        legacy["locations"][0]["hourly"][1]["precipitationProbability"] = json!(95);
        let req: WeatherPayload = serde_json::from_value(legacy).unwrap();
        assert!(data_literal(&req).contains("17:00 降水概率峰值 95%"));
        for offset in [0, MAX_HOURLY_POINTS] {
            let mut invalid = valid_payload();
            invalid["locations"][0]["hourly"][1]["offset"] = json!(offset);
            let req: WeatherPayload = serde_json::from_value(invalid).unwrap();
            assert!(req.validate().unwrap_err().to_string().contains("offset"));
        }
    }

    #[test]
    fn flat_day_marker_and_smoothing_stay_within_actual_temperatures() {
        let curve = catmull_rom(&[0.0, 10.0, 10.0, 0.0], 12);
        assert!(curve.iter().all(|value| (0.0..=10.0).contains(value)));
        let days: Vec<WeatherDay> = serde_json::from_value(json!([
            {"low":-5,"high":5},{"low":0,"high":0},{"low":0,"high":15}
        ]))
        .unwrap();
        assert_eq!(
            daily_bar_geometry(&days),
            vec![(0., 0.5), (0.25, 0.), (0.25, 0.75)]
        );
    }

    #[test]
    fn plot_keeps_full_data_with_narrow_labels() {
        let hours = (0..24)
            .map(|index| WeatherHour {
                label: format!("{index:02}:00"),
                temperature: 20.0 + (index % 5) as f64,
                precipitation_probability: Some(if index % 4 == 0 { 50.0 } else { 0.0 }),
                offset: None,
            })
            .collect::<Vec<_>>();
        let plot = hourly_plot(&hours);
        assert_eq!(plot.points.len(), 24);
        assert_eq!(plot.peak, Some(0));
        assert!(plot.points[0].tick && plot.points[23].tick);
        assert_eq!(plot.low, 0);
        assert_eq!(plot.high, 4);
        assert!(plot
            .points
            .iter()
            .all(|point| point.x >= CHART_PLOT_LEFT && point.x <= CHART_PLOT_RIGHT));
        assert_eq!(plot.curves.len(), 1);
        assert_eq!(plot.curves[0].len(), (hours.len() - 1) * 12 + 1);
        assert!(plot
            .points
            .iter()
            .all(|point| point.bar_height.is_finite() && point.bar_width.is_finite()));
        assert_eq!(plot.points[0].x, CONTENT_WIDTH / 48.0);
        assert_eq!(plot.points[0].bar_width, CONTENT_WIDTH / 24.0 * 0.44);
    }

    #[test]
    fn plot_is_finite_for_empty_flat_and_single_point_series() {
        assert!(hourly_plot(&[]).points.is_empty());
        let one = vec![WeatherHour {
            label: "now".into(),
            temperature: 20.0,
            precipitation_probability: Some(0.0),
            offset: None,
        }];
        let flat = vec![
            WeatherHour {
                label: "a".into(),
                temperature: 20.0,
                precipitation_probability: Some(0.0),
                offset: None,
            },
            WeatherHour {
                label: "b".into(),
                temperature: 20.0,
                precipitation_probability: Some(50.0),
                offset: None,
            },
        ];
        for plot in [hourly_plot(&one), hourly_plot(&flat)] {
            assert!(!plot.points.is_empty());
            for point in plot.points {
                assert!(point.x.is_finite() && point.y.is_finite());
            }
            for (x, y) in plot.curves.iter().flatten() {
                assert!(x.is_finite() && y.is_finite());
            }
        }
        let constant_days = vec![
            WeatherDay {
                label: "今天".into(),
                low: 20.0,
                high: 20.0,
                condition_text: String::new(),
                icon: String::new(),
            },
            WeatherDay {
                label: "明天".into(),
                low: 20.0,
                high: 20.0,
                condition_text: String::new(),
                icon: String::new(),
            },
        ];
        let bars = daily_bar_geometry(&constant_days);
        assert_eq!(bars.len(), 2);
        assert!(bars.iter().all(|(left, width)| {
            left.is_finite() && width.is_finite() && *left == 0.5 && *width == 0.0
        }));
    }

    #[test]
    fn renders_empty_sparse_and_constant_chart_cases() {
        let mut empty = valid_payload();
        empty["locations"][0]["hourly"] = json!([]);
        empty["locations"][0]["daily"] = json!([]);
        empty["locations"][0]["alerts"] = json!([]);
        let (_, empty_width, empty_height) = render(&empty, 1.0).unwrap();
        assert_eq!(empty_width, SINGLE_WIDTH);
        assert!(empty_height > 0);

        let mut constant = valid_payload();
        constant["locations"][0]["hourly"] = json!([
            {"label": "现在", "temperature": 20, "precipitationProbability": 0},
            {"label": "一小时后", "temperature": 20, "precipitationProbability": 100}
        ]);
        constant["locations"][0]["daily"] = json!([
            {"label": "今天", "low": 20, "high": 20, "conditionText": "晴"},
            {"label": "明天", "low": 20, "high": 20, "conditionText": "晴"}
        ]);
        let (_, constant_width, constant_height) = render(&constant, 1.0).unwrap();
        assert_eq!(constant_width, SINGLE_WIDTH);
        assert!(constant_height > empty_height);
    }

    #[test]
    fn renders_single_humidity_or_wind_values() {
        let mut humidity_first = valid_payload();
        humidity_first["locations"][0]["current"]["windText"] = json!("");
        humidity_first["locations"][0]["current"]["humidityText"] = json!("41%");
        humidity_first["locations"][0]["hourly"] = json!([]);
        humidity_first["locations"][0]["daily"] = json!([]);
        humidity_first["locations"][0]["alerts"] = json!([]);
        let humidity_second = {
            let mut value = humidity_first.clone();
            value["locations"][0]["current"]["humidityText"] =
                json!("89%，未来数小时仍将维持较高湿度");
            value
        };
        let (humidity_png_first, humidity_width, humidity_height) =
            render(&humidity_first, 1.0).unwrap();
        let (humidity_png_second, _, _) = render(&humidity_second, 1.0).unwrap();
        assert_eq!(humidity_width, SINGLE_WIDTH);
        assert!(humidity_height > 0);
        assert_ne!(humidity_png_first, humidity_png_second);

        let mut wind_first = valid_payload();
        wind_first["locations"][0]["current"]["humidityText"] = json!("");
        wind_first["locations"][0]["current"]["windText"] = json!("东风 1 级");
        wind_first["locations"][0]["hourly"] = json!([]);
        wind_first["locations"][0]["daily"] = json!([]);
        wind_first["locations"][0]["alerts"] = json!([]);
        let wind_second = {
            let mut value = wind_first.clone();
            value["locations"][0]["current"]["windText"] = json!("东南偏东风 5 级，阵风 7 级");
            value
        };
        let (wind_png_first, wind_width, wind_height) = render(&wind_first, 1.0).unwrap();
        let (wind_png_second, _, _) = render(&wind_second, 1.0).unwrap();
        assert_eq!(wind_width, SINGLE_WIDTH);
        assert!(wind_height > 0);
        assert_ne!(wind_png_first, wind_png_second);
    }

    #[test]
    fn rejects_non_finite_and_out_of_bound_values() {
        let mut req: WeatherPayload = serde_json::from_value(valid_payload()).unwrap();
        req.locations[0].current.temperature = Some(f64::INFINITY);
        assert!(req.validate().unwrap_err().to_string().contains("finite"));

        let mut req: WeatherPayload = serde_json::from_value(valid_payload()).unwrap();
        req.locations[0].current.temperature = Some(MAX_NUMERIC_VALUE + 1.0);
        assert!(req.validate().unwrap_err().to_string().contains("within"));
    }

    #[test]
    fn renders_narrow_width_with_long_content() {
        let payload = valid_payload();
        let (png, width, height) = render(&payload, 1.0).expect("weather template should compile");
        assert!(!png.is_empty());
        assert_eq!(width, SINGLE_WIDTH);

        let mut long = valid_payload();
        long["meta"] = json!("更新于 15:04 · 数据来源：本部和高新校区观测站的天气信息");
        long["locations"][0]["name"] = json!("中国科学技术大学高新校区气象观测点".repeat(4));
        long["locations"][0]["current"]["windText"] =
            json!("东南偏东风 3 级，阵风 5 级，体感舒适但请注意道路湿滑".repeat(3));
        long["locations"][0]["alerts"] = json!([
            "高温黄色预警：未来六小时最高气温将超过三十五摄氏度，请减少户外活动并及时补水。"
                .repeat(4)
        ]);
        let (_, long_width, long_height) =
            render(&long, 1.0).expect("long weather template should compile");
        assert_eq!(long_width, SINGLE_WIDTH);
        assert!(
            long_height > height,
            "long weather text must increase page height"
        );
        assert_eq!(long_width, width);
    }

    #[test]
    fn sizes_canvas_for_one_or_two_columns() {
        let mut payload = valid_payload();
        // Alert banners span both columns. Compare just the forecast rows.
        payload["locations"][0]["alerts"] = json!([]);
        let (_, single_width, single_height) = render(&payload, 1.0).unwrap();
        let location = payload["locations"][0].clone();
        payload["locations"] = json!([location.clone(), location.clone()]);
        let (_, width, height) = render(&payload, 1.0).expect("weather template should compile");
        assert_eq!(single_width, SINGLE_WIDTH);
        assert_eq!(width, DOUBLE_WIDTH);
        // A single campus shares its heading with the card title.
        assert!(
            height.abs_diff(single_height) <= 34,
            "two locations share one row"
        );
        payload["locations"].as_array_mut().unwrap().push(location);
        let (_, three_width, three_height) = render(&payload, 1.0).unwrap();
        assert_eq!(three_width, DOUBLE_WIDTH);
        assert!(three_height > height, "a third location starts a new row");
        let req: WeatherPayload = serde_json::from_value(payload).unwrap();
        let source = build_source(&req);
        assert!(source.contains("name: \"本部\""));
        assert_eq!(source.matches("name: \"本部\"").count(), 3);
    }
}
