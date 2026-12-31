# Export misses

The 69 secrets export missed when the corpus was added, each judged once. Reasonable is a form real tools write, and each of those is fixed. Exotic is an invented form, accepted as a miss. A third group holds values the corpus counts as secrets but that are public identifiers. 29 are reasonable, 29 exotic and 11 identifiers. [baseline.json](baseline.json) holds the current misses.

| Cases | Verdict | Why |
|---|---|---|
| blk-p19-16, pr524-envpair-embedded-12 | reasonable, fixed | an env list inside a config file |
| blk-p20-16, pr524-block-scalar-password-8 | reasonable, fixed | a YAML block scalar under password |
| blk-p21-16, pr524-script-password-flag-16 | reasonable, fixed | a MySQL client with --password in a script |
| blk-p24-16, pr524-json-key-value-pair-8 | reasonable, fixed | a JSON key and value pair |
| blk-p25-16, pr524-json-name-default-16 | reasonable, fixed | a JSON name and default pair |
| blk-r31-16 | reasonable, fixed | a default passed to os.environ.get |
| pr524-args-p-flag-12 | reasonable, fixed | -p after --user in container args |
| pr524-openvpn-static-key, pr548-configmap-openvpn-static-key | reasonable, fixed | an OpenVPN static key, which is private key material |
| pr524-pw-short, pr524-env-admin-pw, pr548-env-admin-pw | reasonable, fixed | PW as a password name |
| pr524-env-admin-password-camel | reasonable, fixed | adminPassWord, a camel case spelling of password |
| pr524-env-slack-webhook-url, pr548-env-slack-webhook-url-other-host | reasonable, fixed | a self-hosted incoming webhook |
| pr524-dburl-no-scheme, pr548-dburl-no-scheme | reasonable, fixed | a database address without a scheme |
| pr548-dburl-oracle-jdbc | reasonable, fixed | an Oracle JDBC URL |
| pr524-annotation-api-token-8 | reasonable, fixed | a token under an api-token annotation |
| gl-adobe-client-secret-line | reasonable, fixed | a token with Adobe's p8e- prefix |
| gl-planetscale-password-line | reasonable, fixed | a token with PlanetScale's pscale_ prefix |
| gl-cloudflare-origin-ca-key-env | reasonable, fixed | a Cloudflare origin CA key |
| gl-curl-auth-header-line | reasonable, fixed | an Authorization header on a curl command |
| gl-curl-auth-user-line | reasonable, fixed | curl -u user:password |
| blk-p01-16 | exotic, accepted | a random value under the name greeting |
| blk-p27 | exotic, accepted | a GitHub token as a label value |
| pr524-label-api-token-16 | exotic, accepted | a token as a label value |
| pr569-node-instance-type-token, pr569-node-nodegroup-token, pr569-node-region-token, pr569-node-zone-token | exotic, accepted | a GitLab token as a node label value |
| blk-p36-16, pr524-text-token-word-12 | exotic, since caught by #594 | a token after the word token in free text |
| blk-p38b-16, blk-p38b-32 | exotic, accepted | UTF-16 with no byte order mark in a ConfigMap string |
| blk-p48-16, blk-p48-32, pr524-crd-annotation-password-assign, pr524-crd-annotation-token-key, pr571-crd-annotation-password | exotic, accepted | a password on a CustomResourceDefinition, which describes a schema |
| pr524-tls-pem-short, pr524-env-tls-pem, pr548-env-tls-pem | exotic, accepted | 14 random characters under a name for PEM material |
| pr524-env-keydata | exotic, accepted | 14 random characters under keyData |
| pr548-dburl-password-with-space | exotic, accepted | an unencoded space in a URL password |
| gl-contentful-delivery-api-token-line, gl-discord-client-secret-line, gl-dropbox-api-token-line, gl-gitter-access-token-line | exotic, accepted | Java or Go source held in a .conf file |
| gl-curl-auth-header-env, gl-curl-auth-user-env, gl-jwt-base64-env, gl-sidekiq-sensitive-url-env | exotic, accepted | an env name made from the gitleaks rule's id |
| gl-adobe-client-id-env, gl-asana-client-id-env, gl-bitbucket-client-id-env, gl-discord-client-id-env, gl-linkedin-client-id-env, gl-looker-client-id-env, gl-messagebird-client-id-env, gl-new-relic-user-api-id-env, gl-sendbird-access-id-env, gl-sumologic-access-id-env | not a secret, accepted | an identifier sent with a secret, not the secret |
| gl-mailgun-pub-key-env | not a secret, accepted | a public key, published by design |
