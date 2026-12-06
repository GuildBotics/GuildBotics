use gb_base::service::ServiceError;
use unicode_casefold::UnicodeCaseFold;

/// The namespace configured for member writes, independently of credentials.
/// Repository paths use ASCII names; namespace comparison follows the
/// frozen host's full Unicode case folding. An empty scope disables writes.
#[derive(Clone, Debug)]
pub struct WriteScope(String);

impl WriteScope {
    pub fn new(namespace: &str) -> Self {
        Self(namespace.into())
    }

    /// Authorize the exact repository/tracker path, not a URL or prefix.
    /// Providers must still apply the service's member permissions.
    pub fn authorize(&self, path: &str) -> Result<(), ServiceError> {
        if !self.0.is_empty()
            && valid_repository_path(path)
            && path
                .rsplit_once('/')
                .is_some_and(|(parent, _)| parent.case_fold().eq(self.0.case_fold()))
        {
            Ok(())
        } else {
            Err(ServiceError::OutOfScope)
        }
    }
}

pub use crate::agent::port::valid_repository_path;
