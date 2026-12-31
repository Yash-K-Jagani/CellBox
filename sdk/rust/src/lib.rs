//! CellBox Rust Client SDK scaffold.

#[derive(Debug, Clone)]
pub struct CellBoxClient {
    pub base_url: String,
    pub api_key: Option<String>,
}

impl CellBoxClient {
    pub fn new(base_url: impl Into<String>, api_key: Option<String>) -> Self {
        Self {
            base_url: base_url.into().trim_end_matches('/').to_string(),
            api_key,
        }
    }

    pub fn sandbox_url(&self, path: &str) -> String {
        format!("{}{}", self.base_url, path)
    }
}
