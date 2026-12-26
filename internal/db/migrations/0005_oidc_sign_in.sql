-- Sign-in with any OpenID Connect provider (docs/design/sign-in.md). Expand only: both checks only widen, so code
-- from before this migration keeps working. Links to google and github, which ginkgo no longer signs in with, stay for
-- the same reason; nothing matches them. An oidc subject is stored after its issuer, hence the longer limit.
SET LOCAL lock_timeout = '5s';

ALTER TABLE user_identities
    DROP CONSTRAINT user_identities_provider_check,
    DROP CONSTRAINT user_identities_subject_check,
    ADD CONSTRAINT user_identities_provider_check CHECK (provider IN ('google', 'github', 'oidc')),
    ADD CONSTRAINT user_identities_subject_check CHECK (length(subject) BETWEEN 1 AND 1024);
