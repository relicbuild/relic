# The client the e2e scenarios run in: every package manager they drive.
# The relic CLI is not in it: the tests mount the one of the server image
# under test at /usr/local/bin/relic, so this image does not change with
# Relic and builds from cache.
FROM debian:trixie-slim
ARG TARGETARCH
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates curl git jq libatomic1 zip unzip xz-utils openjdk-21-jdk-headless maven golang-go python3 python3-venv python3-pip twine \
 && rm -rf /var/lib/apt/lists/*

# Docker's own CLI, matching the docker:29-dind daemons; Debian's docker-cli is 26 and cannot push one
# platform of an image the containerd image store holds as an index.
ARG DOCKER_CLI_VERSION=5:29.10.2-1~debian.13~trixie
ARG DOCKER_APT_KEY_FINGERPRINT=9DC858229FC7DD38854AE2D88D81803C0EBFCD88
RUN apt-get update && apt-get install -y --no-install-recommends gnupg \
 && install -m 0755 -d /etc/apt/keyrings \
 && curl -fsSL https://download.docker.com/linux/debian/gpg -o /etc/apt/keyrings/docker.asc \
 && gpg --show-keys --with-colons /etc/apt/keyrings/docker.asc | grep -q "^fpr:::::::::${DOCKER_APT_KEY_FINGERPRINT}:" \
 && echo "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/debian trixie stable" \
    >/etc/apt/sources.list.d/docker.list \
 && apt-get update && apt-get install -y --no-install-recommends "docker-ce-cli=${DOCKER_CLI_VERSION}" \
 && rm -rf /var/lib/apt/lists/*

ARG JF_VERSION=2.138.1
ARG JF_SHA256_AMD64=603a6ef1cd322ec95e10a9a5939edf64b17b7cdea1ba53b863331e43ad701975
ARG JF_SHA256_ARM64=9171844cc1acc540c240895edb06e0f10a5f8da80e2eab203ac2427b6b259cc9
RUN if [ "$TARGETARCH" = arm64 ]; then arch=arm64 sum=$JF_SHA256_ARM64; else arch=amd64 sum=$JF_SHA256_AMD64; fi \
 && curl -fsSL -o /usr/local/bin/jf "https://releases.jfrog.io/artifactory/jfrog-cli/v2-jf/${JF_VERSION}/jfrog-cli-linux-${arch}/jf" \
 && echo "${sum}  /usr/local/bin/jf" | sha256sum -c - \
 && chmod 0755 /usr/local/bin/jf

ARG GRADLE_VERSION=9.9.4
ARG GRADLE_SHA256=b2e9488498a2495d12f499d55c9a16fc48b1961ef051d384e13276e333de9f9b
RUN curl -fsSL -o /tmp/gradle.zip "https://services.gradle.org/distributions/gradle-${GRADLE_VERSION}-bin.zip" \
 && echo "${GRADLE_SHA256}  /tmp/gradle.zip" | sha256sum -c - \
 && unzip -q /tmp/gradle.zip -d /opt && rm /tmp/gradle.zip \
 && ln -s "/opt/gradle-${GRADLE_VERSION}/bin/gradle" /usr/local/bin/gradle

ARG HELM_VERSION=4.3.3
ARG HELM_SHA256_AMD64=6cdf79e68da335e67f615c89c9ff090ff4733dbfef5ee8fd5f93ffbdd7460656
ARG HELM_SHA256_ARM64=4df87b2eb63600185b960efb3eb16524e4cc50a0165555943639fae4ca462637
RUN if [ "$TARGETARCH" = arm64 ]; then arch=arm64 sum=$HELM_SHA256_ARM64; else arch=amd64 sum=$HELM_SHA256_AMD64; fi \
 && curl -fsSL -o /tmp/helm.tgz "https://get.helm.sh/helm-v${HELM_VERSION}-linux-${arch}.tar.gz" \
 && echo "${sum}  /tmp/helm.tgz" | sha256sum -c - \
 && tar -xzf /tmp/helm.tgz -C /usr/local/bin --strip-components=1 "linux-${arch}/helm" && rm /tmp/helm.tgz

ARG TERRAFORM_VERSION=1.17.3
ARG TERRAFORM_SHA256_AMD64=c020da3e2b9e6ab1484119034bfe4233aa2b1669fc10e2455edded020ccd0510
ARG TERRAFORM_SHA256_ARM64=f776c79bfd8ab9c2ddef36a2a2c27b8b44f9cd0ab56f7e6ce1e39e5884a985db
RUN if [ "$TARGETARCH" = arm64 ]; then arch=arm64 sum=$TERRAFORM_SHA256_ARM64; else arch=amd64 sum=$TERRAFORM_SHA256_AMD64; fi \
 && curl -fsSL -o /tmp/tf.zip "https://releases.hashicorp.com/terraform/${TERRAFORM_VERSION}/terraform_${TERRAFORM_VERSION}_linux_${arch}.zip" \
 && echo "${sum}  /tmp/tf.zip" | sha256sum -c - \
 && unzip -q /tmp/tf.zip terraform -d /usr/local/bin && rm /tmp/tf.zip

ARG DOTNET_VERSION=10.0.405
ARG DOTNET_SHA512_X64=04194d97c08e371b9a91fa0617ad23dc6b228d3f7c776201c01af1433d569f95f3f30c88c6617c3bbc70f54eb8b4c4333a8b02bdb3ec80fb684dce54e2a37da5
ARG DOTNET_SHA512_ARM64=edd11c67120c01ca567547f5eaf018fbff6dad7f3bf09b2528b81f4e52c99aec931be3a486552578b988937ef3fabf7a097e9d9fdc91473c79503ae3cee8d7bb
RUN if [ "$TARGETARCH" = arm64 ]; then arch=arm64 sum=$DOTNET_SHA512_ARM64; else arch=x64 sum=$DOTNET_SHA512_X64; fi \
 && curl -fsSL -o /tmp/dotnet.tgz "https://builds.dotnet.microsoft.com/dotnet/Sdk/${DOTNET_VERSION}/dotnet-sdk-${DOTNET_VERSION}-linux-${arch}.tar.gz" \
 && echo "${sum}  /tmp/dotnet.tgz" | sha512sum -c - \
 && mkdir -p /usr/share/dotnet && tar -xzf /tmp/dotnet.tgz -C /usr/share/dotnet && rm /tmp/dotnet.tgz \
 && ln -s /usr/share/dotnet/dotnet /usr/local/bin/dotnet

RUN apt-get update && apt-get install -y --no-install-recommends ruby ruby-bundler && rm -rf /var/lib/apt/lists/*

ARG NODE_VERSION=26.15.1
ARG NODE_SHA256_X64=382e7f8a496c242fcfa2063d23d7904cb5b0629a6cb059e26548f047511e41ae
ARG NODE_SHA256_ARM64=47740c479c839dec174bfffccda8207540211c4d33031759fa168472f2fa6420
RUN if [ "$TARGETARCH" = arm64 ]; then arch=arm64 sum=$NODE_SHA256_ARM64; else arch=x64 sum=$NODE_SHA256_X64; fi \
 && curl -fsSL -o /tmp/node.tar.xz "https://nodejs.org/dist/v${NODE_VERSION}/node-v${NODE_VERSION}-linux-${arch}.tar.xz" \
 && echo "${sum}  /tmp/node.tar.xz" | sha256sum -c - \
 && tar -xJf /tmp/node.tar.xz -C /usr/local --strip-components=1 --exclude='*.md' --exclude=LICENSE && rm /tmp/node.tar.xz

RUN npm install -g @yarnpkg/cli-dist@4.19.0 pnpm@12.30.1 @modelcontextprotocol/inspector@2.20.0 \
 && pip3 install --no-cache-dir --break-system-packages --ignore-installed poetry==2.5.3 pipenv==2026.14.2

RUN python3 -m venv /opt/conan && /opt/conan/bin/pip install --no-cache-dir conan==2.33.0 \
 && ln -s /opt/conan/bin/conan /usr/local/bin/conan

RUN pip3 install --no-cache-dir --break-system-packages --ignore-installed huggingface_hub==2.8.0 hf_xet==1.8.2

RUN apt-get update && apt-get install -y --no-install-recommends cargo && rm -rf /var/lib/apt/lists/*

ARG HELMFILE_VERSION=1.9.0
ARG HELMFILE_SHA256_AMD64=8508bb7791ec5e934810f41f5d4919677819723499153245d182294c103ba563
ARG HELMFILE_SHA256_ARM64=4cc00f45bfab617804d442c157e9c1cf302ec762508316d2108e501717390aec
RUN if [ "$TARGETARCH" = arm64 ]; then arch=arm64 sum=$HELMFILE_SHA256_ARM64; else arch=amd64 sum=$HELMFILE_SHA256_AMD64; fi \
 && curl -fsSL -o /tmp/helmfile.tgz "https://github.com/helmfile/helmfile/releases/download/v${HELMFILE_VERSION}/helmfile_${HELMFILE_VERSION}_linux_${arch}.tar.gz" \
 && echo "${sum}  /tmp/helmfile.tgz" | sha256sum -c - \
 && tar -xzf /tmp/helmfile.tgz -C /usr/local/bin helmfile && rm /tmp/helmfile.tgz

ARG CRANE_VERSION=0.22.1
ARG CRANE_SHA256_AMD64=0ab7a1d6932a213aed964ce97666c3077fe691c8606413674a8b3e0b9ec4cda0
ARG CRANE_SHA256_ARM64=898c0cff975f898a33e8c4580bdafb0e7c02c7faa33374e946762f97c4ab7110
RUN if [ "$TARGETARCH" = arm64 ]; then arch=arm64 sum=$CRANE_SHA256_ARM64; else arch=x86_64 sum=$CRANE_SHA256_AMD64; fi \
 && curl -fsSL -o /tmp/crane.tgz "https://github.com/google/go-containerregistry/releases/download/v${CRANE_VERSION}/go-containerregistry_Linux_${arch}.tar.gz" \
 && echo "${sum}  /tmp/crane.tgz" | sha256sum -c - \
 && tar -xzf /tmp/crane.tgz -C /usr/local/bin crane && rm /tmp/crane.tgz

ARG UV_VERSION=0.14.0
ARG UV_SHA256_AMD64=5ef099434875a9c9178db4c6d058b829f9b0619aaf9258ee38dec848acc216b9
ARG UV_SHA256_ARM64=8c02faed8eca1fba99194a9ee56c4795ff78d894bb28559cc2898257d7a88fef
RUN if [ "$TARGETARCH" = arm64 ]; then arch=aarch64 sum=$UV_SHA256_ARM64; else arch=x86_64 sum=$UV_SHA256_AMD64; fi \
 && curl -fsSL -o /tmp/uv.tgz "https://github.com/astral-sh/uv/releases/download/${UV_VERSION}/uv-${arch}-unknown-linux-gnu.tar.gz" \
 && echo "${sum}  /tmp/uv.tgz" | sha256sum -c - \
 && tar -xzf /tmp/uv.tgz -C /usr/local/bin --strip-components=1 "uv-${arch}-unknown-linux-gnu/uv" && rm /tmp/uv.tgz

ARG KIND_VERSION=0.33.0
ARG KIND_SHA256_AMD64=aee6151561422756b764a4ae28e7f44cda5af5a9eead3cc9985112b1de8d8e0d
ARG KIND_SHA256_ARM64=20022bee6cfcd5086cb7234d218e3454e6090022f2a8f55d1fa7fcf42c3867a2
RUN if [ "$TARGETARCH" = arm64 ]; then arch=arm64 sum=$KIND_SHA256_ARM64; else arch=amd64 sum=$KIND_SHA256_AMD64; fi \
 && curl -fsSL -o /usr/local/bin/kind "https://github.com/kubernetes-sigs/kind/releases/download/v${KIND_VERSION}/kind-linux-${arch}" \
 && echo "${sum}  /usr/local/bin/kind" | sha256sum -c - \
 && chmod 0755 /usr/local/bin/kind

RUN apt-get update && apt-get install -y --no-install-recommends skopeo && rm -rf /var/lib/apt/lists/*

ARG TOFU_VERSION=1.13.12
ARG TOFU_SHA256_AMD64=febcebe26ebe2929634b30af516666aa37ca41a96d327c05282180e3f135eaa7
ARG TOFU_SHA256_ARM64=527353c62e14b9204064511e0b41edf01891e920f4ae916bf729513ac850ddc1
RUN if [ "$TARGETARCH" = arm64 ]; then arch=arm64 sum=$TOFU_SHA256_ARM64; else arch=amd64 sum=$TOFU_SHA256_AMD64; fi \
 && curl -fsSL -o /tmp/tofu.tgz "https://github.com/opentofu/opentofu/releases/download/v${TOFU_VERSION}/tofu_${TOFU_VERSION}_linux_${arch}.tar.gz" \
 && echo "${sum}  /tmp/tofu.tgz" | sha256sum -c - \
 && tar -xzf /tmp/tofu.tgz -C /usr/local/bin tofu && rm /tmp/tofu.tgz

# mvn reads the plugins a build uses from a read-only tail of its local
# repository, so scenarios fetch only what they test through Relic
# (commons-lang3 3.14.0, which they depend on, is left out).
COPY test/e2e/client/maven-seed/ /tmp/maven-seed/
RUN cd /tmp/maven-seed \
 && mvn -B -q -Dmaven.repo.local=/opt/m2-seed deploy -DaltDeploymentRepository=seed::file:///tmp/maven-seed/deployed \
 && mvn -B -q -Dmaven.repo.local=/opt/m2-seed dependency:resolve dependency:get -Dartifact=relic.seed:seed:1.0.0 \
      -DremoteRepositories=seed::default::file:///tmp/maven-seed/deployed \
 && mvn -B -q -Dmaven.repo.local=/opt/m2-seed -N org.apache.maven.plugins:maven-wrapper-plugin:3.3.4:wrapper -Dtype=only-script \
 && rm -rf /opt/m2-seed/relic /opt/m2-seed/org/apache/commons/commons-lang3/3.14.0 /tmp/maven-seed \
 && find /opt/m2-seed -name '_remote.repositories' -delete \
 && chmod -R a+rX /opt/m2-seed

ENV MAVEN_ARGS=-Dmaven.repo.local.tail=/opt/m2-seed MAVEN_OPTS=-Dmaven.repo.local.tail=/opt/m2-seed
RUN apt-get update && apt-get install -y --no-install-recommends rpm && rm -rf /var/lib/apt/lists/*
RUN apt-get update && apt-get install -y --no-install-recommends git-lfs && rm -rf /var/lib/apt/lists/*
ENV JF=/usr/local/bin/jf CI=true JFROG_CLI_REPORT_USAGE=false NODE_USE_SYSTEM_CA=1 \
    DOTNET_CLI_TELEMETRY_OPTOUT=1 DOTNET_NOLOGO=1 DOTNET_SKIP_FIRST_TIME_EXPERIENCE=1 \
    DOTNET_SYSTEM_GLOBALIZATION_INVARIANT=1
COPY test/e2e/client/setup.sh test/e2e/client/scenario.sh /e2e/
CMD ["sleep", "infinity"]
