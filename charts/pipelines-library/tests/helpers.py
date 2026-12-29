import tempfile
import yaml
from subprocess import PIPE, check_output


def kind_builder(helm_chart):
    results = {}
    for resource in helm_chart:
        if resource:
            kind = resource["kind"].lower()
            if kind not in results:
                results[kind] = {}
            results[kind][resource["metadata"]["name"]] = resource
    return results


def helm_template(config, show_only=()):
    with tempfile.NamedTemporaryFile() as temp:
        with open(temp.name, "w") as values:
            values.write(config)
        helm_cmd = f"helm template release-name -f {temp.name} ./charts/pipelines-library --namespace=ns"
        helm_cmd += "".join(f" --show-only {template}" for template in show_only)
        output = check_output(helm_cmd.split(), stderr=PIPE)
        helm_chart = yaml.load_all(output, Loader=yaml.FullLoader)

        return kind_builder(helm_chart)


def container_env(container):
    return {e["name"]: e.get("value") for e in container["env"]}
