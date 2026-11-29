# Store: keys and the IAM permissions each one needs

The store is a local directory or an S3 bucket that every machine sharing it reads and writes.
A local store needs no setup beyond the directory.
An S3 store is one bucket that `recall init` creates on the first machine, and every other machine joins with `recall init --join s3://<bucket>`.
It needs two IAM policies: one for the profile that creates the bucket, once, and one for the profile every machine runs with.
recall talks to S3 itself, so the AWS CLI is optional.

## Init asks for the profiles and names the bucket

On "yes, and other machines will join", init asks for a run profile, written as `store.s3.profile`, and a setup profile, used once and never written, from the section headers of `~/.aws/config`.
It names the bucket `chat-archive-<account id>-<region>-an` unless `store.s3.bucket` names one, makes no AWS call before "Good to go?", and creates the bucket after it.
A joining machine, through `--join` or "no, join an existing store", asks for its run profile, defaulting to a configured `store.s3.profile`, prints the run policy its agents need, and never takes the claim.
With no terminal, `--join` uses a configured `store.s3.profile` or the default credential chain, runs automatically, and observes nothing now.
Once you confirm, a joining machine reads which machines archive to the bucket and which proposes, and stops, writing nothing, when the bucket doesn't answer.
When a config file loaded after init's drop-in names another profile, region, or bucket than init uses, init names that file, takes no claim, proposes nothing, and writes no review or repo keys.
Init never prints credentials or tokens.

## Every machine writes and reads its own prefixes

| Prefix | Written by | Read by | Holds |
| --- | --- | --- | --- |
| `<harness>/<host>/<year>/W<week>.tar.zst` | every archiving host, never overwritten | `recall observe --archives`, and the unobserved-host warning | one week of one host's transcripts |
| `analysis/<harness>/…` | every learning host, never overwritten | every learning host | map observations, pull-request evidence, and native memory notes |
| `analysis/hits/<harness>/…` | every learning host, never overwritten | every learning host | rule hits |
| `analysis/reviews/<host>/…` | a host that isn't the reducer, after a forced reduce and apply | the reducer, which deletes each one once it's folded into the ledger | reviews the store ledger doesn't carry yet |
| `learn/reducer` | `recall init` on an unclaimed store, a reduce on an unclaimed store, and `recall init --claim` | every learning host | the proposing machine |
| `learn/proposer` | the same writes, beside `learn/reducer` | a learning host, when `learn/reducer` is absent | the proposing machine, under its new name |
| `ledger/<timestamp>Z` | the reducer, never overwritten | every learning host, newest first | versions of the rule ledger |
| `learn/write-check/<host>` | `recall init` and `recall config doctor`, which delete it at once | nothing | an empty object that proves the run profile can write |

On an S3 store, a host writes its observations, rule hits, memory notes, and evidence under `analysis/` to `~/.local/state/recall/pending/` first, under the same keys, and `recall sync` uploads the ones the bucket lacks; `analysis/reviews/` goes straight to the bucket.
`<harness>` is `claude`, `kiro`, or the name of a `[harness.<name>]` table read through a `format`, such as an import's ([import.md](import.md)).
Each is its own prefix, so the run policy needs `<name>/*` beside `claude/*`, and the policy `recall init` prints names every agent init turns on, including those `--advanced` keeps or turns on.
A joining machine prints the run policy its own agents need, and the policy the run profile carries must include each of their prefixes.
`learn/proposer` is the claim's new name, and this release writes it beside `learn/reducer`, which older releases read and write.
`learn/reducer` holds the claim while both exist, since an older release that moves the claim writes only that one.
A run policy from an older release grants only `learn/reducer`, and recall skips the refused write of `learn/proposer`.
Uploads that never overwrite use `If-None-Match: *`; IAM can't require that header, so the policy can't enforce it.

## IAM actions follow from the calls recall makes

- `s3:ListBucket` on the bucket, for every prefix a host lists, and for `HeadBucket`, which init's setup profile calls to see whether the bucket exists.
- `s3:PutObject` for every write.
- `s3:GetObject` for every read, and for every existence check: recall skips work it finds already stored with `HeadObject`, which S3 authorizes as `s3:GetObject`.
- `s3:ListBucket` with no prefix condition for a missing key to answer 404: without it, `HeadObject` and `GetObject` on a missing key answer 403, since `HEAD` carries no prefix for a condition to match.
- `s3:DeleteObject` only on `analysis/reviews/*`, for the reducer, and on `learn/write-check/*`, for the write check. Nothing else in the store is ever deleted.
- `s3:CreateBucket` and `s3:PutBucketPolicy`, once, for the setup profile.

## The setup profile needs three actions on the one bucket

`recall init` prints policies, with the bucket name filled in, before its summary screen whenever it sets up or joins an s3 store, including a bucket a config file already names.
"Yes, and other machines will join" prints this policy and the run policy; with `store.s3.endpoint` set it prints only the run policy, since init creates no bucket and sets no policy there.
A joining machine, through `--join` or "no, join an existing store", prints only the run policy its agents need.
Init prints neither when it keeps the shared store the config already names, and this page has both.
The setup profile creates the bucket and puts its policy, once, and recall never writes it to config.
[policies/](policies/) holds each of the three policies on this page as a JSON file, for this page's placeholder bucket.

```json
{
  "Statement": [
    {
      "Action": [
        "s3:CreateBucket",
        "s3:PutBucketPolicy",
        "s3:ListBucket"
      ],
      "Effect": "Allow",
      "Resource": "arn:aws:s3:::chat-archive-123456789012-us-west-2-an",
      "Sid": "RecallBucketSetup"
    }
  ],
  "Version": "2012-10-17"
}
```

Every ARN recall prints or sends uses the region's partition: `aws-cn` in a `cn-` region, `aws-us-gov` in a `us-gov-` region, and `aws` elsewhere.
`CreateBucket` sends no `x-amz-object-ownership` header, so it needs no `s3:PutBucketOwnershipControls`, and no action covers the account regional namespace header ([CreateBucket](https://docs.aws.amazon.com/AmazonS3/latest/API/API_CreateBucket.html)).
The defaults below were confirmed with an administrator profile, so these three actions are enough by AWS's documented permission rules, not by a run that held only them.
Init reads the account ID without calling STS for it, so the setup policy needs no `sts:GetCallerIdentity`.
Before the confirmation it reads only the config files and the environment, in the SDK's own order.
With no profile chosen, environment access keys come first, and only with both a key ID and a secret; then an environment web identity role; then the profile `AWS_PROFILE` or `default` names.
In a profile, `role_arn` wins, since the SDK assumes that role after resolving the profile's own credentials; then static keys, with their `aws_account_id` or the account the access key ID encodes; then `sso_account_id`.
After the confirmation, init retrieves each profile's credentials once before its first bucket or store call, and once in all when the run and setup profiles are the same one, which for a `role_arn` profile is `sts:AssumeRole`, for SSO a token call, and for `credential_process` runs the process; `--dry-run` never retrieves them.
When none of the config's sources names the account, the setup profile's credentials name it.
A failure to retrieve them stops init with one line, "the AWS profile <name>'s credentials didn't work", so it never reads as a refused call or a missing bucket; `recall config doctor`'s write check does the same for the run profile.
Every other command that calls S3 prints the same line when the SDK fails to get credentials, such as an `sts:AssumeRole` that answers 403, instead of a refused bucket call.
When the credentials don't carry it either, init stops and asks for `recall config set store.s3.bucket <name>`.
A bucket name in the namespace form carries its region, which init uses over the profile's.
A `store.s3.bucket` set before init names the bucket, and the profile, region, and bucket init used replace any set before.

## The run profile needs one policy on every machine

`recall init` prints this policy too, and every machine's `store.s3.profile` uses it: uploads, reads, the write check, and the claim and ledger writes any machine takes on after `recall init --claim`.
This one is for a bucket with the harnesses `claude` and `kiro`; drop or add a `<harness>/*` entry in the read and write statements for each one enabled.
Its `s3:ListBucket` has no prefix condition, so a missing key answers 404 rather than 403.

```json
{
  "Statement": [
    {
      "Action": "s3:ListBucket",
      "Effect": "Allow",
      "Resource": "arn:aws:s3:::chat-archive-123456789012-us-west-2-an",
      "Sid": "ListRecallBucket"
    },
    {
      "Action": "s3:GetObject",
      "Effect": "Allow",
      "Resource": [
        "arn:aws:s3:::chat-archive-123456789012-us-west-2-an/claude/*",
        "arn:aws:s3:::chat-archive-123456789012-us-west-2-an/kiro/*",
        "arn:aws:s3:::chat-archive-123456789012-us-west-2-an/analysis/*",
        "arn:aws:s3:::chat-archive-123456789012-us-west-2-an/ledger/*",
        "arn:aws:s3:::chat-archive-123456789012-us-west-2-an/learn/reducer",
        "arn:aws:s3:::chat-archive-123456789012-us-west-2-an/learn/proposer"
      ],
      "Sid": "ReadRecallObjects"
    },
    {
      "Action": "s3:PutObject",
      "Effect": "Allow",
      "Resource": [
        "arn:aws:s3:::chat-archive-123456789012-us-west-2-an/claude/*",
        "arn:aws:s3:::chat-archive-123456789012-us-west-2-an/kiro/*",
        "arn:aws:s3:::chat-archive-123456789012-us-west-2-an/analysis/*",
        "arn:aws:s3:::chat-archive-123456789012-us-west-2-an/ledger/*",
        "arn:aws:s3:::chat-archive-123456789012-us-west-2-an/learn/reducer",
        "arn:aws:s3:::chat-archive-123456789012-us-west-2-an/learn/proposer"
      ],
      "Sid": "WriteRecallObjects"
    },
    {
      "Action": "s3:DeleteObject",
      "Effect": "Allow",
      "Resource": "arn:aws:s3:::chat-archive-123456789012-us-west-2-an/analysis/reviews/*",
      "Sid": "ProposingMachinePrunesFoldedReviews"
    },
    {
      "Action": [
        "s3:PutObject",
        "s3:DeleteObject"
      ],
      "Effect": "Allow",
      "Resource": "arn:aws:s3:::chat-archive-123456789012-us-west-2-an/learn/write-check/*",
      "Sid": "InitWriteCheck"
    }
  ],
  "Version": "2012-10-17"
}
```

A machine that only archives needs less: `s3:ListBucket` and `s3:PutObject` on `<harness>/*`.
With only those, `recall config doctor`'s write check and `recall status`'s read of the claim are refused.
A missing grant on the reduce path fails the run.
The reduce takes the claim on an unclaimed store and probes the ledger write before its model call, so a reducer without these grants stops before spending anything.
The probe repeats the newest ledger version's upload, with its own bytes and `If-None-Match`, which writes nothing; on a store with no version yet it has nothing to probe, and the first publish reports a denial instead, after the proposals are saved.
`recall config doctor` writes and deletes `learn/write-check/<host>` to check the run profile, after asking.

## A new bucket gets S3's defaults, and init adds only the HTTPS-only policy

After the confirmation, init calls `HeadBucket` with the setup profile, and only when no bucket answers does it call `CreateBucket` and `PutBucketPolicy` with a policy that denies every request not made over HTTPS.

```json
{
  "Statement": [
    {
      "Action": "s3:*",
      "Condition": {
        "Bool": {
          "aws:SecureTransport": "false"
        }
      },
      "Effect": "Deny",
      "Principal": "*",
      "Resource": [
        "arn:aws:s3:::chat-archive-123456789012-us-west-2-an",
        "arn:aws:s3:::chat-archive-123456789012-us-west-2-an/*"
      ],
      "Sid": "DenyInsecureTransport"
    }
  ],
  "Version": "2012-10-17"
}
```

A name in the namespace form, such as the default `chat-archive-<account id>-<region>-an`, is created in the account regional namespace; a configured name outside that form is created in the global namespace.
A bucket that already exists keeps its own policy: `PutBucketPolicy` replaces a bucket's whole policy, so init prints the HTTPS-only statement for the owner to merge.
When `CreateBucket` succeeds and `PutBucketPolicy` is refused, init says the bucket exists without its HTTPS-only policy, names the grant, and prints the `aws s3api put-bucket-policy` command that applies it.
Then init writes and deletes `learn/write-check/<host>` and reads `learn/reducer` with the run profile, and only then writes config and claims the store.
The rest is S3's default for a new bucket, confirmed on a bucket created the same way:

- **Block Public Access is on,** with all four settings true, and ACLs are off: "Amazon S3 now automatically enables S3 Block Public Access and disables S3 access control lists (ACLs) for all new S3 buckets in all AWS Regions" ([AWS News Blog](https://aws.amazon.com/blogs/aws/amazon-s3-block-public-access-another-layer-of-protection-for-your-accounts-and-buckets/)), for buckets "created using the S3 API, S3 CLI, the AWS SDKs, or AWS CloudFormation templates" ([AWS News Blog](https://aws.amazon.com/blogs/aws/heads-up-amazon-s3-security-changes-are-coming-in-april-of-2023/)).
- **Object ownership is `BucketOwnerEnforced`:** "By default, `ObjectOwnership` is set to `BucketOwnerEnforced` and ACLs are disabled" ([CreateBucket](https://docs.aws.amazon.com/AmazonS3/latest/API/API_CreateBucket.html)).
- **Every object is encrypted with SSE-S3 (AES256),** with S3 Bucket Keys off and SSE-C uploads blocked: "all new object uploads to Amazon S3 are automatically encrypted at no additional cost" ([S3 User Guide](https://docs.aws.amazon.com/AmazonS3/latest/userguide/bucket-encryption.html)).
- **The HTTPS-only policy passes Block Public Access,** since its only `"Principal": "*"` is a `Deny`, and the bucket's policy status reads not public; the user guide recommends this `aws:SecureTransport` deny ([S3 User Guide](https://docs.aws.amazon.com/AmazonS3/latest/userguide/access-control-block-public-access.html)).
- **Only the bucket's own account can create a name ending in `-<account id>-<region>-an`** ([bucket naming rules](https://docs.aws.amazon.com/AmazonS3/latest/userguide/bucketnamingrules.html)); the namespace is unavailable in Middle East (Bahrain) and Middle East (UAE) ([namespaces](https://docs.aws.amazon.com/AmazonS3/latest/userguide/gpbucketnamespaces.html)), where `recall config set store.s3.bucket <name>` names a bucket outside it.

An S3-compatible store doesn't get AWS's defaults.
With `store.s3.endpoint` set, init asks for no setup profile, creates no bucket, and sets no policy: blocking public access, encrypting objects, and denying plain HTTP are the owner's to apply on that store.

## Recall keeps every object and sets no lifecycle rule

A lifecycle rule may expire the weekly archives, the `<harness>/` prefixes, and nothing else.
It must not expire `analysis/`, `ledger/`, or `learn/`: those are the store's state, its observations, rule ledger, and proposing machine's claim.

## Redaction changes what an archive holds

Redaction is on by default: secret-shaped tokens in a week's transcripts are replaced with `[REDACTED:<kind>]` as the tarball is built, and in each observation's text and quote before it is stored; the files on disk are never changed.
The same redaction runs on the session text each observe and each replay send to the model, and on the observation text and quotes each propose sends.
The cache key is computed from the session as it is, so turning redaction on or off observes no session again.
`recall archive` and `recall archive build` print one line per week that says how many tokens were replaced.
Redaction is pattern-based and lossy: it catches token shapes (cloud and API keys, private key blocks, credential headers, JWTs, and passwords in URLs, command flags, and assignments), not every secret, and the archive no longer holds what it replaced.
A secret in any other shape gets through.
`recall config set archive-chats.redact false` turns it off, for an archive that must hold the transcripts byte for byte.
